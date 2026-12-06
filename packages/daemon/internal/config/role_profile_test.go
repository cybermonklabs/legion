package config

import (
	"strings"
	"testing"
)

// The project key that once selected the role catalog is gone: a file that still names it is
// refused as an unknown key of its project, whatever its value, a null one included, and the same
// file without it, the remedy, loads.
func TestRebuiltOnlyConfigRefusesRemovedProfileKey(t *testing.T) {
	if _, err := Load(writeConfigFile(t, minimalFile), noEnv); err != nil {
		t.Fatalf("load a file that names no role_profile: %v", err)
	}
	const want = `Unknown key "projects.DEMO.role_profile"`
	for _, setting := range []string{"rebuilt", "legacy", "null", "ignored-value"} {
		t.Run("profile="+setting, func(t *testing.T) {
			body := strings.Replace(minimalFile, "  DEMO: {}", "  DEMO: {role_profile: "+setting+"}", 1)
			if body == minimalFile {
				t.Fatal("the fixture holds no `  DEMO: {}` line to name the key in")
			}
			if _, err := Load(writeConfigFile(t, body), noEnv); err == nil || err.Error() != want {
				t.Fatalf("load a file that names role_profile: %v; want %q", err, want)
			}
		})
	}
}
