package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

func TestRebuiltOnlyConfigAcceptsProfileKey(t *testing.T) {
	baseline, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"", "rebuilt", "legacy", "null", "ignored-value"} {
		t.Run("profile="+setting, func(t *testing.T) {
			body := minimalFile
			if setting != "" {
				body = strings.Replace(body, "  DEMO: {}", "  DEMO: {role_profile: "+setting+"}", 1)
			}
			cfg, err := Load(writeConfigFile(t, body), noEnv)
			if err != nil {
				t.Fatalf("load retained profile key: %v", err)
			}
			if !reflect.DeepEqual(cfg.Projects, baseline.Projects) {
				t.Fatalf("ignored profile changed projects: %+v, want %+v", cfg.Projects, baseline.Projects)
			}
			state := t.TempDir()
			composer, err := prompts.New(state)
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range prompts.ComposedRoles() {
				parts, err := composer.Compose(role, role == claim.RoleArchitect)
				if err != nil || len(parts.RolePromptPaths) != 1 ||
					!strings.HasPrefix(parts.RolePromptPaths[0], filepath.Join(state, "prompts", "roles")+string(filepath.Separator)) {
					t.Fatalf("profile %q composed %s as %v, %v; want rebuilt", setting, role, parts.RolePromptPaths, err)
				}
			}
		})
	}
}
