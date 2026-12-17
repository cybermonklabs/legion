package textcheck

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// The machine-readable configuration reference lists the App and role configuration keys.
func TestTheConfigReferenceSaysWhatAnAppAndARoleTake(t *testing.T) {
	listed := map[string]bool{}
	for _, key := range config.ConfigReference() {
		listed[key.Name] = true
	}
	for _, name := range []string{"github_apps", "role_types"} {
		if !listed[name] {
			t.Errorf("the configuration reference has no key %s", name)
		}
	}
}
