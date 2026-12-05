package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A null value is an unset key throughout the loader (describedMembers), so it selects legacy as
// an omitted key does.
func TestProjectRoleProfileDefaultsToLegacyAndSelectsOnlyKnownCatalogs(t *testing.T) {
	for word, want := range map[string]string{"": "legacy", "null": "legacy", "legacy": "legacy", "rebuilt": "rebuilt", "unknown": ""} {
		t.Run(word, func(t *testing.T) {
			text := "{}"
			if word != "" {
				text = "role_profile: " + word
			}
			var document yaml.Node
			if err := yaml.Unmarshal([]byte(text), &document); err != nil {
				t.Fatal(err)
			}
			project, _, err := readProject(document.Content[0], "projects.ACME")
			if want == "" {
				if err == nil || !strings.Contains(err.Error(), "role_profile") {
					t.Fatalf("profile %q returned %v, want a refusal naming role_profile", word, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := project.RoleProfile.Word(); got != want {
				t.Fatalf("profile %q resolved to %q, want %q", word, got, want)
			}
		})
	}
}
