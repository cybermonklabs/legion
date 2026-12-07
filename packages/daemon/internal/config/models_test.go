package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// `models` lists the models a role may name, in the file's order, and the file without the key, or
// with an empty list, lists none (nil); each value the key cannot take, a null among them, is
// refused naming the key and the value or the entry at fault, by the daemon's load and the check's
// alike, and warns nothing: the release before refuses the key itself, so no file an earlier
// release took holds one. A typo that a load leaving the entry out would take, `[m-a m-b]` for
// `[m-a, m-b]`, would list no model, and the boot would stop each task whose plan role names one
// (workflow's TestATypoInModelsRefusesTheLoadAndStopsNoTask).
func TestTheModelsKeyIsReadAndRefused(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		want      []string
		refusal   string
	}{
		{name: "two models", key: "models: [m-one, m-two]\n", want: []string{"m-one", "m-two"}},
		{name: "no key"},
		{name: "an empty list", key: "models: []\n"},
		{name: "a scalar", key: "models: m-one\n", refusal: `models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got "m-one"`},
		{name: "a quoted null", key: "models: \"null\"\n", refusal: `models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got "null"`},
		{name: "a mapping", key: "models: {m-one: x}\n", refusal: "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got a mapping"},
		{name: "a null", key: "models: null\n", refusal: "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got null"},
		{name: "no value", key: "models:\n", refusal: "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got null"},
		{name: "a tilde", key: "models: ~\n", refusal: "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got null"},
		{name: "a number", key: "models: [7]\n", refusal: "models[0] must be a model's name"},
		{name: "a mapping entry", key: "models: [m-one, {name: m-two}]\n", refusal: "models[1] must be a model's name"},
		{name: "an empty entry", key: "models: [\"\"]\n", refusal: "models[0] is empty"},
		{name: "white space", key: "models: [\"a b\"]\n", refusal: `models[0] is "a b", which holds white space: a model's name is one word`},
		{name: "a missing comma", key: "models: [m-a m-b]\n", refusal: `models[0] is "m-a m-b", which holds white space: a model's name is one word`},
		{name: "an option", key: "models: [m-one, \"--resume=x\"]\n",
			refusal: `models[1] is "--resume=x", which a launch cannot pass as the one argument after --model: a model's name does not begin with "-" and holds no control or format character`},
		{name: "a format character", key: "models: [\"m\\u202eone\"]\n",
			refusal: `models[0] is "m\u202eone", which a launch cannot pass as the one argument after --model: a model's name does not begin with "-" and holds no control or format character`},
		{name: "a model named twice", key: "models: [m, m]\n", refusal: "models names m twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, tc.key+minimalFile)
			for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
				cfg, err := load(path, noEnv)
				if tc.refusal != "" {
					if err == nil || !strings.Contains(err.Error(), tc.refusal) {
						t.Fatalf("%s with %q = %v (warnings %q), want a refusal naming %q", name, tc.key, err, cfg.Warnings, tc.refusal)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s with %q: %v", name, tc.key, err)
				}
				if !slices.Equal(cfg.Models, tc.want) || (tc.want == nil) != (cfg.Models == nil) || len(cfg.Warnings) != 0 {
					t.Fatalf("%s with %q: Models = %#v, warnings %q; want %#v and no warning", name, tc.key, cfg.Models, cfg.Warnings, tc.want)
				}
			}
		})
	}
}

// A token pasted into `models` is refused as any other value the key cannot take, by the daemon's
// load and the check's alike, and the refusal names its place, never its text: a scalar by its kind,
// an entry that holds white space or that a launch cannot pass after `--model` by its index, and a
// model named twice by the index of each of its two entries, the index counted from 0 as for every
// refusal of the key. Some forms hold the token inside a longer value (`m-one,<token>`,
// `m-two <token>`, `--model=<token>`, `anthropic/<token>`), whose run the refusal finds wherever it
// stands. The rule is the token rule of the daemon's printing (tokenShaped), so of fakeTokens each
// that holds a run (holdsFakeRun, read in lower case) is tried, and the base64 one, whose runs are
// too short and hold no digit, is not: no reader of that rule withholds it. A value that holds no
// token's run is quoted as written (TestTheModelsKeyIsReadAndRefused).
//
// It reads the refusal's text for each 8-character piece of the token, as
// TestATokenThatFitsTheRoleGrammarIsNeverPrinted does.
func TestAModelsValueThatHoldsATokenIsRefusedByItsPlace(t *testing.T) {
	tried := 0
	for _, token := range fakeTokens() {
		if !holdsFakeRun(strings.ToLower(token.text)) {
			continue
		}
		tried++
		for name, form := range map[string]struct{ key, place string }{
			"a scalar":                        {"models: \"" + token.text + "\"\n", "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got a scalar that holds a token's run"},
			"a scalar beside a model":         {"models: \"m-one," + token.text + "\"\n", "models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got a scalar that holds a token's run"},
			"an entry that holds white space": {"models: [m-one, \"m-two " + token.text + "\"]\n", "models[1] is a name that holds a token's run, which holds white space: a model's name is one word"},
			"an entry that reads as an option": {"models: [\"--model=" + token.text + "\"]\n",
				"models[0] is a name that holds a token's run, which a launch cannot pass as the one argument after --model: a model's name does not begin with \"-\" and holds no control or format character"},
			"a model named twice":         {"models: [\"" + token.text + "\", m-one, \"" + token.text + "\"]\n", "models[2] names the model models[0] names"},
			"a model inside a name twice": {"models: [\"anthropic/" + token.text + "\", \"anthropic/" + token.text + "\"]\n", "models[1] names the model models[0] names"},
		} {
			t.Run(name+"/"+token.shape, func(t *testing.T) {
				path := writeConfigFile(t, form.key+minimalFile)
				for loader, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
					_, err := load(path, noEnv)
					if err == nil || !strings.Contains(err.Error(), form.place) {
						t.Fatalf("%s = %v, want a refusal naming %q", loader, err, form.place)
					}
					holdsNoPiece(t, err, token.text)
				}
			})
		}
	}
	if tried == 0 {
		t.Fatal("no fake token holds a token's run, so no row tries one")
	}
}

// The deployment a plan is judged against lists its models, `models` then each model a role of
// `roles` names that `models` lacks, so a deployment that set a role's model before `models`
// existed lists that model; it gives each role the harness `worker_backends` names, Oh My Pi where
// it names none, and each role of `roles` its model. The names no role of the deployment takes are
// the one list a role of a plan cannot take either (plan.LegionNames), and `owner` is in neither.
func TestTheDeploymentListsItsModelsAndHarnesses(t *testing.T) {
	const checker = "roles: {checker: {type: testing, prompt_file: checker.md, model: m-two}}\n"
	cfg, err := Load(rolesFile(t, "models: [m-one]\n"+checker+"worker_backends: {implementer: claude}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := cfg.ListedModels(), []string{"m-one", "m-two"}; !slices.Equal(got, want) {
		t.Errorf("ListedModels() = %v, want %v", got, want)
	}
	deployment := cfg.Deployment()
	if got, want := deployment.Models, []string{"m-one", "m-two"}; !slices.Equal(got, want) {
		t.Errorf("Deployment().Models = %v, want %v", got, want)
	}
	if got := deployment.Roles["implementer"].Backend; got != "claude" {
		t.Errorf("Deployment().Roles[implementer].Backend = %q, want claude", got)
	}
	if got, want := deployment.Roles["checker"], (plan.RoleDef{Name: "checker", Type: plan.TypeTesting, Model: "m-two", Backend: "omp"}); got != want {
		t.Errorf("Deployment().Roles[checker] = %+v, want %+v", got, want)
	}
	if got, want := deployment.Roles["reviewer"], (plan.RoleDef{Name: "reviewer", Type: plan.TypeReview, Phase: phase.Reviewing, Backend: "omp"}); got != want {
		t.Errorf("Deployment().Roles[reviewer] = %+v, want %+v", got, want)
	}

	cfg, err = Load(rolesFile(t, "models: [m-two]\n"+checker), noEnv)
	if err != nil {
		t.Fatalf("Load with the role's model listed: %v", err)
	}
	if got, want := cfg.ListedModels(), []string{"m-two"}; !slices.Equal(got, want) {
		t.Errorf("ListedModels() of a file that lists the role's model = %v, want %v", got, want)
	}

	for _, name := range plan.LegionNames() {
		_, err := Load(rolesFile(t, "roles: {"+name+": {type: testing, prompt_file: checker.md}}\n"), noEnv)
		if want := "roles." + name + " names a role of Legion's own: a deployment defines roles of its own names"; err == nil || err.Error() != want {
			t.Errorf("Load of roles.%s = %v, want %q", name, err, want)
		}
		p := plan.Plan{Tasks: []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "implementer"}}}}, Roles: []plan.PlanRole{{Name: name, Type: plan.TypeTesting}}}
		want := []plan.Refusal{{Reason: "the plan defines the role " + name + ", which the deployment or Legion defines already; a role of a plan takes a name of its own."}}
		if got := plan.Validate(p, deployment); !reflect.DeepEqual(got, want) {
			t.Errorf("Validate of a plan role %s = %+v, want %+v", name, got, want)
		}
	}
	cfg, err = Load(rolesFile(t, "roles: {owner: {type: testing, prompt_file: owner.md}}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load of roles.owner: %v", err)
	}
	if _, ok := cfg.Deployment().Roles["owner"]; !ok {
		t.Error("Deployment() of roles.owner holds no role owner")
	}
}
