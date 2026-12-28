package config

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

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
		})
	}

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

func TestTheDeploymentHoldsLegionsOwnRoles(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := plan.Deployment{Roles: plan.BuiltinRoles(), GHDirBesideFiles: true}
	if got := cfg.Deployment(); !reflect.DeepEqual(got, want) {
		t.Errorf("Deployment() = %+v, want Legion's own roles %+v", got, want)
	}
}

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
