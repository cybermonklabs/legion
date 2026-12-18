package config

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// `role_types` adds types of a step to Legion's five, in the file's order, and a file that names
// none reads none (nil); the types a role may have (StepTypes) are the five, then those. A type is
// a word of the role grammar (roleWordShape), so one outside it, a token's run or a run of 16
// letters and digits among them, is refused by its place alone (roleEntryAt); a type that is one
// of the five, or one named twice, is named.
func TestRoleTypesAreReadAndRefused(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		types      []plan.Type
	}{
		{name: "no role_types"},
		{name: "a type", body: "role_types: [security]\n", types: []plan.Type{"security"}},
		{name: "a type of two words of 8 and 9 letters", body: "role_types: [security-reviewers]\n", types: []plan.Type{"security-reviewers"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !reflect.DeepEqual(cfg.RoleTypes, tc.types) {
				t.Errorf("RoleTypes = %v, want %v", cfg.RoleTypes, tc.types)
			}
			five := []plan.Type{plan.TypeDesign, plan.TypePlanning, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview}
			if got, want := cfg.StepTypes(), append(five, tc.types...); !reflect.DeepEqual(got, want) {
				t.Errorf("StepTypes = %v, want %v", got, want)
			}
		})
	}

	// The two words above written as one are a run of 17 letters, which holds no digit: the role
	// grammar refuses it for its run of 16 alone. It is joined at run time, so no line here holds it.
	letterRun := "security" + "reviewers"
	for _, tc := range []struct{ name, body, want string }{
		{"not a list", "role_types: security\n",
			"role_types must be an array of non-empty strings"},
		{"a type outside the grammar", "role_types: [Security]\n",
			"role_types entry 1 is outside the role grammar: a type is " + roleGrammarWords},
		{"a type that is one of the five", "role_types: [testing]\n",
			"role_types names testing, which is one of Legion's five types"},
		{"a type of 33 characters", "role_types: [security, a-type-name-of-thirty-three-chars]\n",
			"role_types entry 2 is outside the role grammar: a type is " + roleGrammarWords},
		{"a type holding a token's run", "role_types: [checker2025]\n",
			"role_types entry 1 is outside the role grammar: a type is " + roleGrammarWords},
		{"a type holding a run of 16 letters", "role_types: [security, " + letterRun + "]\n",
			"role_types entry 2 is outside the role grammar: a type is " + roleGrammarWords},
		{"a type named twice", "role_types: [security, security]\n",
			"role_types names security twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

// The deployment a plan is judged against holds Legion's own roles (plan.BuiltinRoles) and no other
// role: a role an issue's plan defines is added by the reader of that plan (plan.RolesOf). The
// types a role of a plan may have are Legion's five, then each `role_types` adds.
func TestTheDeploymentHoldsLegionsOwnRoles(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := plan.Deployment{Roles: plan.BuiltinRoles(), Types: plan.LegionTypes(), GHDirBesideFiles: true}
	if got := cfg.Deployment(); !reflect.DeepEqual(got, want) {
		t.Errorf("Deployment() = %+v, want Legion's own roles %+v", got, want)
	}
	added, err := Load(writeConfigFile(t, minimalFile+"role_types: [security]\n"), noEnv)
	if err != nil {
		t.Fatalf("Load with role_types: %v", err)
	}
	if got, want := added.Deployment().Types, append(plan.LegionTypes(), "security"); !reflect.DeepEqual(got, want) {
		t.Errorf("Deployment().Types with role_types [security] = %v, want %v", got, want)
	}
}

// The deployment a plan is judged against says whether its runtime keeps a claim's GitHub directory
// beside the claim's files: tmux keeps it there, `<claim>-gh` in the secrets directory, where the
// claim of a role `<n>-gh` would write its own file at the path of agent `<n>`'s directory, and a
// pod keeps it in a volume of its own (plan.Deployment.GHDirBesideFiles).
func TestTheDeploymentSaysWhetherItsRuntimeKeepsAClaimsGitHubDirectoryBesideItsFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		beside     bool
	}{
		{name: "tmux", file: minimalFile, beside: true},
		{name: "kubernetes", file: kubernetesFile, beside: false},
	} {
		cfg, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation under %s: %v", tc.name, err)
		}
		if got := cfg.Deployment().GHDirBesideFiles; got != tc.beside {
			t.Errorf("Deployment().GHDirBesideFiles under %s = %t, want %t", tc.name, got, tc.beside)
		}
		if got := cfg.Deployment().PodSlots; got == tc.beside {
			t.Errorf("Deployment().PodSlots under %s = %t, want the opposite of GHDirBesideFiles", tc.name, got)
		}
	}
}

// The deployment a plan is judged against carries the names of the operator's pod volumes under
// the kubernetes runtime, whose every issue pod carries them beside the volumes of its slots, and
// none under tmux, which builds no pod (plan.Deployment.PodVolumes).
func TestTheDeploymentCarriesTheOperatorsPodVolumesUnderKubernetesAlone(t *testing.T) {
	const volumes = "    pod:\n      volumes:\n" +
		"        - name: gh-cache\n          config_map: {name: legion-cache}\n" +
		"        - name: state-implementer-2\n          config_map: {name: legion-state}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+volumes), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation of runtime.kubernetes.pod.volumes: %v", err)
	}
	if got, want := cfg.Deployment().PodVolumes, []string{"gh-cache", "state-implementer-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Deployment().PodVolumes under kubernetes = %v, want %v", got, want)
	}
	cfg, err = LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation under tmux: %v", err)
	}
	if got := cfg.Deployment().PodVolumes; got != nil {
		t.Errorf("Deployment().PodVolumes under tmux = %v, want none", got)
	}
}
