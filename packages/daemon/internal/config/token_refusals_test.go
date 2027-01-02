package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type fakeToken struct {
	shape, text string
	mixed       bool
}

func fakeTokens() []fakeToken {
	return []fakeToken{
		{shape: "32-hex", text: "deadbeefcafe0123456789abcdef0123"},
		{shape: "base36", text: "kq7zm2xw9rt4pvn8ys3lgj5"},
		{shape: "40-hex", text: "deadbeefcafe0123456789abcdef0123456789ab"},
		{shape: "ghp", text: "ghp" + "_" + "FAKE0tokenONLY1forTHE2configTESTS3xZ", mixed: true},
		{shape: "base64", text: "FAKEsecretKEY/forTHE+configTESTS/onlyAB1", mixed: true},
		{shape: "sk-ant", text: "sk-ant" + "-api03-" + strings.Repeat("Fake0Key_For0Config-Tests0Only-", 3) + "AA", mixed: true},
		{shape: "glpat", text: "glpat" + "-" + "FAKE0token1ONLYxTEST", mixed: true},
	}
}

var (
	fakeHexRun          = regexp.MustCompile(`[0-9a-f]{8,}`)
	fakeAlphanumericRun = regexp.MustCompile(`[a-z0-9]{10,}`)
)

func holdsFakeRun(text string) bool {
	if fakeHexRun.MatchString(text) {
		return true
	}
	return slices.ContainsFunc(fakeAlphanumericRun.FindAllString(text, -1), func(run string) bool {
		return strings.ContainsAny(run, "0123456789")
	})
}

func holdsNoPiece(t *testing.T, err error, token string) {
	t.Helper()
	for i := 0; i+8 <= len(token); i++ {
		if strings.Contains(err.Error(), token[i:i+8]) {
			t.Fatalf("the refusal %q holds %q of the token", err, token[i:i+8])
		}
	}
}

func TestATokenThatFitsTheRoleGrammarIsNeverPrinted(t *testing.T) {
	for _, token := range fakeTokens() {
		if token.mixed && holdsFakeRun(token.text) {
			t.Fatalf("the token %.7s… holds a token's run, so it does not show that the grammar refuses a token tokenShaped misses", token.text)
		}
	}
	hookOf := func(role string) string {
		return "hooks: [{name: nudge, on: work_back, every: 1, roles: [" + role + "], prompt: Look again.}]\n"
	}
	stepsOf := func(role string) string {
		return strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n  DEMO: {default_steps: [implementer, "+role+"]}\n", 1)
	}
	for _, token := range fakeTokens() {
		for name, reader := range map[string]struct{ body, place string }{
			"worker_backends":   {minimalFile + "worker_backends: {" + token.text + ": omp}\n", " at line 18 "},
			"role_config_files": {minimalFile + "role_config_files: {" + token.text + ": [/etc/a.yml]}\n", " at line 18 "},
			"role_types":        {minimalFile + "role_types: [security, " + token.text + "]\n", "role_types entry 2 "},
			"a hook's roles":    {minimalFile + hookOf(token.text), "hooks[0].roles entry 1 "},
			"default_steps":     {stepsOf(token.text), "projects.DEMO.default_steps entry 2 "},
			"an experiment's roles": {experimentsFile("{alpha: {roles: [implementer, "+token.text+"], variants: [{name: only}]}}", ""),
				"projects.DEMO.experiments.alpha.roles entry 2 "},
			"production_check": {productionCheckFile(token.text), "projects.DEMO.production_check at line 7 "},
		} {
			t.Run(name+"/"+token.shape, func(t *testing.T) {
				_, err := Load(writeConfigFile(t, reader.body), noEnv)
				if err == nil {
					t.Fatalf("Load took the token as a role's name or a type, want it refused")
				}
				if !strings.Contains(err.Error(), reader.place) {
					t.Fatalf("the refusal %q does not name %q", err, reader.place)
				}
				holdsNoPiece(t, err, token.text)
			})
		}
	}
	const digitToken = "0123456789abcdef0123456789abcdef"
	for name, entry := range map[string]string{
		"a 32-hex token that starts with a digit": digitToken,
		"a role and a token in one entry":         "implementer " + digitToken,
	} {
		t.Run("default_steps/"+name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, stepsOf(entry)), noEnv)
			if err == nil {
				t.Fatalf("Load took the entry %q, want it refused", entry)
			}
			if !strings.Contains(err.Error(), "default_steps entry 2 ") {
				t.Fatalf("the refusal %q names no entry 2", err)
			}
			holdsNoPiece(t, err, digitToken)
		})
	}
	want := `worker_backends names "ghost", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`
	if _, err := Load(writeConfigFile(t, minimalFile+"worker_backends: {ghost: omp}\n"), noEnv); err == nil || err.Error() != want {
		t.Fatalf("Load of a role of the grammar = %v, want it named as written: %q", err, want)
	}
}

func TestATokenWhereAWordANameOrAPathGoesIsNeverPrinted(t *testing.T) {
	project := func(entry string) string {
		return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {"+entry+"}\n", 1)
	}
	hooks := func(hooks string) string { return minimalFile + "hooks: [" + hooks + "]\n" }
	asName := ghrepo.IsName
	asOwner := func(token string) bool { return repositoryShape.MatchString(token + "/a") }
	for place, takes := range map[string]func(string) bool{"a repository's name": asName, "an owner": asOwner} {
		if !slices.ContainsFunc(fakeTokens(), func(token fakeToken) bool {
			return token.mixed && takes(token.text) && !holdsFakeRun(token.text) && holdsFakeRun(strings.ToLower(token.text))
		}) {
			t.Fatalf("no token of mixed case whose token's run shows only in lower case fits %s, so no row tries one there", place)
		}
	}
	asExperimentName := experimentNamePattern.MatchString
	upper := strings.ToUpper
	asVariable := func(token string) bool { return providerVarName.MatchString("AGENT_SECRETS_" + upper(token)) }
	for _, token := range fakeTokens() {
		for name, reader := range map[string]struct {
			body, place string
			mixedOnly   bool
			takes       func(token string) bool
		}{
			"a hook's moves": {body: hooks("{name: nudge, on: work_back, every: 1, roles: [implementer], moves: [" + token.text + "], prompt: Look again.}"),
				place: "hooks[0].moves entry 1 "},
			"a hook's name twice": {body: hooks("{name: " + token.text + ", on: work_back, every: 1, roles: [implementer], prompt: A.}, {name: " + token.text + ", on: work_back, every: 1, roles: [tester], prompt: B.}"),
				place: "hooks[1].name is the name hooks[0] already carries"},
			"a hook's on": {body: hooks("{name: nudge, on: " + token.text + ", every: 1, roles: [implementer], prompt: A.}"),
				place: "hooks[0].on at line 18 "},
			"worker_backends' backend": {body: minimalFile + "worker_backends: {implementer: " + token.text + "}\n",
				place: "worker_backends.implementer at line 18 "},
			"an experiment's mode": {body: experimentsFile("{alpha: {mode: "+token.text+", variants: [{name: only}, {name: other}]}}", ""),
				place: "projects.DEMO.experiments.alpha.mode at line 7 "},
			"an experiment's unit": {body: experimentsFile("{alpha: {unit: "+token.text+", variants: [{name: only}]}}", ""),
				place: "projects.DEMO.experiments.alpha.unit at line 7 "},
			"an experiment's on_variant": {body: experimentsFile("{alpha: {mode: on, on_variant: "+token.text+", variants: [{name: only}, {name: other}]}}", ""),
				place: "projects.DEMO.experiments.alpha.on_variant at line 7 "},
			"a variant's plan": {body: experimentsFile("{alpha: {mode: random, unit: issue, variants: [{name: a, plan: "+token.text+"}, {name: b, plan: default}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants.a.plan at line 7 "},
			"a variant's name": {body: experimentsFile("{alpha: {variants: [{name: "+token.text+"}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants[0] name must match ", mixedOnly: true},
			"a variant's instructions": {body: experimentsFile("{alpha: {variants: [{name: only, instructions: "+token.text+"}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants.only.instructions must be "},
			"a variant's config_files": {body: experimentsFile("{alpha: {variants: [{name: only, config_files: ["+token.text+"]}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants.only.config_files entry 1 "},
			"role_config_files' overlay": {body: minimalFile + "role_config_files: {implementer: [" + token.text + "]}\n",
				place: "role_config_files.implementer entry 1 "},
			"controller": {body: minimalFile + "controller: " + token.text + "\n",
				place: "controller has no key's shape"},
			"project": {body: strings.Replace(minimalFile, "project: DEMO\n", "project: "+token.text+"\n", 1),
				place: "project is no Dispatch project key"},
			"a project's commit_issue_trailer_repos": {body: project("commit_issue_trailer_repos: [" + token.text + "]"),
				place: "projects.DEMO.commit_issue_trailer_repos[0] must be "},
			"a project's commit_issue_trailer_repos, ending in .git": {body: project("commit_issue_trailer_repos: [acme/" + token.text + ".git]"),
				place: "projects.DEMO.commit_issue_trailer_repos[0] must be "},
			"one commit_issue_trailer_repos repository twice": {body: project("commit_issue_trailer_repos: [acme/" + token.text + ", ACME/" + token.text + "]"),
				place: "projects.DEMO.commit_issue_trailer_repos[1] names the repository projects.DEMO.commit_issue_trailer_repos[0] names", takes: asName},
			"two commit_issue_trailer_repos repositories a rename makes one": {body: project("commit_issue_trailer_repos: [acme/"+token.text+", acme/gadgets]") +
				"repository_renames: [{from: acme/" + token.text + ", to: acme/gadgets}]\n",
				place: "projects.DEMO.commit_issue_trailer_repos[0] and projects.DEMO.commit_issue_trailer_repos[1] (acme/gadgets) name one repository", takes: asName},
			"repository_renames": {body: minimalFile + "repository_renames: [{from: " + token.text + ", to: acme/widgets}]\n",
				place: "repository_renames[0].from must be "},
			"repository_renames' to": {body: minimalFile + "repository_renames: [{from: acme/widgets, to: " + token.text + "}]\n",
				place: "repository_renames[0].to must be "},
			"repository_renames' from, ending in .git": {body: minimalFile + "repository_renames: [{from: acme/" + token.text + ".git, to: acme/widgets}]\n",
				place: "repository_renames[0].from must be "},
			"repository_renames' to, ending in .git": {body: minimalFile + "repository_renames: [{from: acme/widgets, to: acme/" + token.text + ".git}]\n",
				place: "repository_renames[0].to must be "},
			"a repository renamed to itself": {body: minimalFile + "repository_renames: [{from: acme/" + token.text + ", to: Acme/" + token.text + "}]\n",
				place: "repository_renames: rename 0 (repository_renames[0].from -> repository_renames[0].to) renames a repository to itself", takes: asName},
			"one owner's repositories renamed to two owners": {body: minimalFile + "repository_renames: [{from: " + token.text + "/b, to: c/d}, {from: " + token.text + "/e, to: f/g}]\n",
				place: "move repositories of the owner of repository_renames[1].from to two owners, f and c", takes: asOwner},
			"leak_check.repository": {body: minimalFile + "leak_check: {repository: " + token.text + ", manifest_sha256: " + theManifestSHA256 + "}\n",
				place: "leak_check.repository must be "},
			"leak_check.repository, ending in .git": {body: minimalFile + "leak_check: {repository: acme/" + token.text + ".git, manifest_sha256: " + theManifestSHA256 + "}\n",
				place: "leak_check.repository must be "},
			"leak_check.manifest_sha256": {body: minimalFile + "leak_check: {repository: " + theLeakCheckRepository + ", manifest_sha256: " + token.text + "}\n",
				place: "leak_check.manifest_sha256 must be "},
			"dispatch_url's scheme": {body: strings.Replace(minimalFile, "dispatch_url: http://127.0.0.1:8080", "dispatch_url: "+token.text+"://127.0.0.1:8080", 1),
				place: "dispatch_url"},
			"an experiment's name twice": {body: experimentsFile("{"+token.text+": {variants: [{name: only}]}, "+token.text+": {variants: [{name: other}]}}", ""),
				place: "projects.DEMO.experiments[1] names the experiment projects.DEMO.experiments[0] names", takes: asExperimentName},
			"a refusal of an experiment the token names": {body: experimentsFile("{"+token.text+": {mode: bogus, variants: [{name: only}]}}", ""),
				place: `projects.DEMO.experiments[0].mode must be off, on, random, or hash (got "bogus")`, takes: asExperimentName},
			"two experiments that set plan, one the token names": {body: experimentsFile("{"+token.text+": {unit: issue, variants: [{name: a, plan: default}]}, beta: {unit: issue, variants: [{name: b, plan: owner}]}}", ""),
				place: "projects.DEMO.experiments[0] and projects.DEMO.experiments.beta both set plan", takes: asExperimentName},
			"on_variant's list of variants, one the token names": {body: experimentsFile("{alpha: {mode: on, on_variant: other, variants: [{name: "+token.text+"}, {name: only}]}}", ""),
				place: `projects.DEMO.experiments.alpha.on_variant names "other", which is no variant of the experiment (variants[0], only)`, takes: asExperimentName},
			"a variant's name twice": {body: experimentsFile("{alpha: {variants: [{name: "+token.text+"}, {name: "+token.text+"}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants[1] names the variant projects.DEMO.experiments.alpha.variants[0] names", takes: asExperimentName},
			"a refusal of a variant the token names": {body: experimentsFile("{alpha: {variants: [{name: "+token.text+", weight: 0}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants[0].weight must be a whole number above zero (got 0)", takes: asExperimentName},
			"a variant the token names that names no plan": {body: experimentsFile("{alpha: {unit: issue, variants: [{name: only, plan: default}, {name: "+token.text+"}]}}", ""),
				place: "projects.DEMO.experiments.alpha.variants[1] names no plan", takes: asExperimentName},
			"experiments.memory's variants, one the token names": {body: experimentsFile("{memory: {variants: [{name: memory}, {name: "+token.text+"}]}}", ""),
				place: "projects.DEMO.experiments.memory names the variants memory, variants[1]: ", takes: asExperimentName},
			"an AGENT_SECRETS_ provider variable": {body: minimalFile + "provider_keys: {AGENT_SECRETS_" + upper(token.text) + ": A_KEY}\n",
				place: "provider_keys names the variable of entry 1: an AGENT_SECRETS_* variable", takes: asVariable},
			"a provider variable twice": {body: minimalFile + "provider_keys: {" + upper(token.text) + ": A_KEY, " + upper(token.text) + ": B_KEY}\n",
				place: "provider_keys entry 2 names the variable entry 1 names", takes: asVariable},
			"a provider variable whose value is no string": {body: minimalFile + "provider_keys: {" + upper(token.text) + ": [a]}\n",
				place: "provider_keys value for the variable of entry 1 (the key that holds it) must be a string", takes: asVariable},
			"a provider variable whose file is not absolute": {body: minimalFile + "provider_keys: {" + upper(token.text) + ": 'file:relative'}\n",
				place: "provider_keys value for the variable of entry 1 names a file by a path that is not absolute", takes: asVariable},
			"a provider variable whose key is no name": {body: minimalFile + "provider_keys: {" + upper(token.text) + ": 'a b'}\n",
				place: "provider_keys value for the variable of entry 1 (the key that holds it) must be ", takes: asVariable},
			"a pane's spend attributes": {body: minimalFile + "runtime: {tmux: {pane_env: {OTEL_RESOURCE_ATTRIBUTES: \"acme.project=legion," + token.text + "\"}}}\n",
				place: "runtime.tmux.pane_env names OTEL_RESOURCE_ATTRIBUTES with " + spendAttributesRule + ": its member 2 "},
			"an overlay twice": {body: minimalFile + "role_config_files: {implementer: [/" + token.text + ", /" + token.text + "]}\n",
				place: "role_config_files.implementer entry 2 names the path entry 1 names"},
			"an overlay every role names": {body: minimalFile + "runtime: {tmux: {pi_config_files: [/" + token.text + "]}}\nrole_config_files: {implementer: [/" + token.text + "]}\n",
				place: "role_config_files.implementer entry 1 is already every role's overlay (runtime.tmux.pi_config_files)"},
		} {
			if reader.mixedOnly && !token.mixed || reader.takes != nil && !reader.takes(token.text) {
				continue
			}
			t.Run(name+"/"+token.shape, func(t *testing.T) {
				_, err := Load(writeConfigFile(t, reader.body), noEnv)
				if err == nil {
					t.Fatalf("the load took the token, want it refused")
				}
				if !strings.Contains(err.Error(), reader.place) {
					t.Fatalf("the refusal %q does not name %q", err, reader.place)
				}
				holdsNoPiece(t, err, token.text)
				holdsNoPiece(t, err, upper(token.text))
				holdsNoPiece(t, err, strings.ToLower(token.text))
			})
		}
	}
	for _, key := range []string{"DEAD" + "BEEF", "A1B2C3" + "D4E5"} {
		projects := func(lines string) string {
			return strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n  DEMO: {}\n"+lines, 1)
		}
		for name, reader := range map[string]struct{ body, place string }{
			"a refusal of the project":    {projects("  " + key + ": {production_check: bogus}\n"), `projects[1].production_check must be off or tester (got "bogus")`},
			"the project's key twice":     {projects("  " + key + ": {}\n  " + key + ": {}\n"), "projects[2] names the project projects[1] names: "},
			"the project's default_steps": {projects("  " + key + ": {default_steps: [implementer, checker]}\n"), "projects[1].default_steps: step 2 of task default names the role checker"},
			"the project's memory":        {projects("  " + key + ": {memory: {mode: on}}\n"), "projects[1].memory is on and names no config_files"},
			"two of the project's experiments that set plan": {projects("  " + key + ": {experiments: {alpha: {unit: issue, variants: [{name: a, plan: default}]}, beta: {unit: issue, variants: [{name: b, plan: owner}]}}}\n"),
				"projects[1].experiments.alpha and projects[1].experiments.beta both set plan"},
			"two of the project's trailer repositories a rename makes one": {projects("  "+key+": {commit_issue_trailer_repos: [acme/widgets, acme/gadgets]}\n") +
				"repository_renames: [{from: acme/widgets, to: acme/gadgets}]\n",
				"projects[1].commit_issue_trailer_repos[0] (acme/widgets) and projects[1].commit_issue_trailer_repos[1] (acme/gadgets) name one repository"},
			"the daemon's own project": {strings.Replace(minimalFile, "project: DEMO\n", "project: "+key+"\n", 1),
				"projects must configure the project the key project names, the daemon's own"},
		} {
			t.Run(name+"/"+key, func(t *testing.T) {
				_, err := Load(writeConfigFile(t, reader.body), noEnv)
				if err == nil {
					t.Fatalf("Load took the file, want it refused")
				}
				if !strings.Contains(err.Error(), reader.place) {
					t.Fatalf("the refusal %q does not name %q", err, reader.place)
				}
				holdsNoPiece(t, err, key)
			})
		}
	}
	for name, reader := range map[string]struct {
		body, place, value string
	}{
		"a variant's weight below 1, of many digits": {
			body:  experimentsFile("{alpha: {variants: [{name: only, weight: -1234"+"5678}]}}", ""),
			place: "projects.DEMO.experiments.alpha.variants.only.weight must be a whole number above zero: ", value: "1234" + "5678"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, reader.body), noEnv)
			if err == nil {
				t.Fatalf("the load took the value, want it refused")
			}
			if !strings.Contains(err.Error(), reader.place) {
				t.Fatalf("the refusal %q does not name %q", err, reader.place)
			}
			holdsNoPiece(t, err, reader.value)
		})
	}
}

func TestADigitFreeAccessKeyIdWhereAProviderVariableGoesIsNeverPrinted(t *testing.T) {
	const pasted = "AKIA" + "QWERTYUIOPASDFGH"
	for name, reader := range map[string]struct {
		body, place string
	}{
		"an AGENT_SECRETS_ provider variable": {body: minimalFile + "provider_keys: {AGENT_SECRETS_" + pasted + ": A_KEY}\n",
			place: "provider_keys names the variable of entry 1: an AGENT_SECRETS_* variable"},
		"a provider variable twice": {body: minimalFile + "provider_keys: {" + pasted + ": A_KEY, " + pasted + ": B_KEY}\n",
			place: "provider_keys entry 2 names the variable entry 1 names"},
		"a provider variable whose value is no string": {body: minimalFile + "provider_keys: {" + pasted + ": [a]}\n",
			place: "provider_keys value for the variable of entry 1 (the key that holds it) must be a string"},
		"a provider variable whose file is not absolute": {body: minimalFile + "provider_keys: {" + pasted + ": 'file:relative'}\n",
			place: "provider_keys value for the variable of entry 1 names a file by a path that is not absolute"},
		"a provider variable whose key is no name": {body: minimalFile + "provider_keys: {" + pasted + ": 'a b'}\n",
			place: "provider_keys value for the variable of entry 1 (the key that holds it) must be "},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, reader.body), noEnv)
			if err == nil {
				t.Fatalf("the load took the file, want it refused")
			}
			if !strings.Contains(err.Error(), reader.place) {
				t.Fatalf("the refusal %q does not name %q", err, reader.place)
			}
			holdsNoPiece(t, err, pasted)
			holdsNoPiece(t, err, strings.ToLower(pasted))
		})
	}
}

func TestATokenWhereABootReadFileGoesIsNeverPrinted(t *testing.T) {
	hook := func(name, promptFile string) string {
		return minimalFile + "hooks: [{name: " + name + ", on: work_back, every: 1, roles: [implementer], prompt_file: " + promptFile + "}]\n"
	}
	variantRead := func(t *testing.T, block string) error {
		experiment := loadedConfig(t, experimentsFile(block, "")).Projects["DEMO"].Experiments[0]
		variant := experiment.Variants[0]
		_, err := ReadVariantInstructions(experiment.Name, variant.Name, variant.InstructionsPath)
		return err
	}
	blocked := func(t *testing.T) string {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	occupied := func(t *testing.T, path string) {
		if err := os.MkdirAll(filepath.Join(path, "held"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	declared := func(t *testing.T, block string) (string, Variant) {
		list := loadedConfig(t, experimentsFile(block, "")).ExperimentsDeclared()
		experiment := list[len(list)-1]
		return experiment.Name, experiment.Variants[0]
	}
	for _, token := range fakeTokens() {
		for name, reader := range map[string]struct {
			read  func(t *testing.T) error
			place string
			takes func(token string) bool
		}{
			"instructions": {read: func(t *testing.T) error {
				_, err := loadedConfig(t, minimalFile+"instructions: "+token.text+"\n").ReadInstructions()
				return err
			}, place: "instructions names a file that could not be read: it does not exist"},
			"plan_guidance": {read: func(t *testing.T) error {
				_, err := loadedConfig(t, minimalFile+"plan_guidance: "+token.text+"\n").ReadPlanGuidance()
				return err
			}, place: "plan_guidance names a file that could not be read: it does not exist"},
			"a hook's prompt_file": {read: func(t *testing.T) error {
				_, err := ReadHookPrompt(0, loadedConfig(t, hook("nudge", token.text)).Hooks[0])
				return err
			}, place: "hook nudge prompt_file names a file that could not be read: it does not exist"},
			"a hook's name": {read: func(t *testing.T) error {
				_, err := ReadHookPrompt(0, loadedConfig(t, hook(token.text, "missing.md")).Hooks[0])
				return err
			}, place: "hooks[0].prompt_file /"},
			"the controller's instructions": {read: func(t *testing.T) error {
				cfg, err := LoadController(controllerFile(t, requiredControllerKeys+"instructions: "+token.text+"\n"), "")
				if err != nil {
					t.Fatalf("LoadController: %v, want the file loaded: the loader reads no instructions file", err)
				}
				_, err = cfg.ReadInstructions()
				return err
			}, place: "instructions names a file that could not be read: it does not exist"},
			"the memory block's instructions": {read: func(t *testing.T) error {
				_, err := ReadMemoryInstructions(loadedConfig(t, memoryFile("{instructions: /"+token.text+"}", "")).Projects["DEMO"].Memory.InstructionsPath)
				return err
			}, place: "memory instructions names a file that could not be read: it does not exist"},
			"a variant's instructions": {read: func(t *testing.T) error {
				return variantRead(t, "{alpha: {variants: [{name: only, instructions: /"+token.text+"}]}}")
			}, place: "instructions of experiment alpha variant only names a file that could not be read: it does not exist"},
			"the instructions of a variant and an experiment the token names": {read: func(t *testing.T) error {
				return variantRead(t, "{"+token.text+": {variants: [{name: "+token.text+", instructions: /nonexistent/legion/absent.md}]}}")
			}, place: "instructions file /nonexistent/legion/absent.md of experiment " + tokenNameShown + " variant " + tokenNameShown + " could not be read: ",
				takes: experimentNamePattern.MatchString},
			"the state directory of the deployment's copy": {read: func(t *testing.T) error {
				return WriteDeploymentInstructions([]byte("Look first.\n"), filepath.Join(blocked(t), token.text), "DEMO")
			}, place: "create the state directory: "},
			"the deployment's copy": {read: func(t *testing.T) error {
				stateDir := filepath.Join(t.TempDir(), token.text)
				occupied(t, DeploymentInstructionsCopy(stateDir))
				return WriteDeploymentInstructions([]byte("Look first.\n"), stateDir, "DEMO")
			}, place: "write the deployment instructions' copy in the state directory: "},
			"the state directory of the plan guidance's copy": {read: func(t *testing.T) error {
				return WritePlanGuidance([]byte("Look first.\n"), filepath.Join(blocked(t), token.text), "DEMO")
			}, place: "create the state directory: "},
			"the plan guidance's copy": {read: func(t *testing.T) error {
				stateDir := filepath.Join(t.TempDir(), token.text)
				occupied(t, PlanGuidanceCopy(stateDir))
				return WritePlanGuidance([]byte("Look first.\n"), stateDir, "DEMO")
			}, place: "write the plan guidance's copy in the state directory: "},
			"the state directory of the copy of a variant the token names": {read: func(t *testing.T) error {
				experiment, variant := declared(t, "{"+token.text+": {variants: [{name: "+token.text+", instructions: /etc/legion/x.md}]}}")
				return WriteVariantInstructions([]byte("Look first.\n"), blocked(t), "DEMO", experiment, variant)
			}, place: "create the state directory of the instructions' copy of projects.DEMO.experiments[0].variants[0]: ",
				takes: experimentNamePattern.MatchString},
			"the copy of a variant the token names": {read: func(t *testing.T) error {
				experiment, variant := declared(t, "{"+token.text+": {variants: [{name: "+token.text+", instructions: /etc/legion/x.md}]}}")
				stateDir := t.TempDir()
				occupied(t, VariantInstructionsFile(stateDir, experiment, variant))
				return WriteVariantInstructions([]byte("Look first.\n"), stateDir, "DEMO", experiment, variant)
			}, place: "write the instructions' copy of projects.DEMO.experiments[0].variants[0]: ",
				takes: experimentNamePattern.MatchString},
		} {
			if reader.takes != nil && !reader.takes(token.text) {
				continue
			}
			t.Run(name+"/"+token.shape, func(t *testing.T) {
				err := reader.read(t)
				if err == nil {
					t.Fatalf("the read took a file no one wrote, want it refused")
				}
				if !strings.Contains(err.Error(), reader.place) {
					t.Fatalf("the refusal %q does not name %q", err, reader.place)
				}
				holdsNoPiece(t, err, token.text)
			})
		}
	}
}

func loadedConfig(t *testing.T, body string) Config {
	t.Helper()
	cfg, err := Load(writeConfigFile(t, body), noEnv)
	if err != nil {
		t.Fatalf("Load: %v, want the file loaded: the loader reads no instructions or prompt file", err)
	}
	return cfg
}
