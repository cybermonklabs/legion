package omplaunch

import (
	"path/filepath"
	"testing"
)

func TestAgentCatalogSelectionKeepsLegacyDiscoveryAndRootsRebuiltInTheLaunchProfile(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home}
	for _, profile := range []string{"", "legacy"} {
		catalog, err := InstalledAgentCatalog(env, home, profile)
		if err != nil || catalog != "" {
			t.Fatalf("legacy profile %q changed ordinary discovery: %q, %v", profile, catalog, err)
		}
	}
	catalog, err := InstalledAgentCatalog(env, home, "rebuilt")
	want := filepath.Join(home, ".omp", "plugins", "node_modules", "@sjawhar", "pi-legion", "profiles", "rebuilt")
	if err != nil || catalog != want {
		t.Fatalf("rebuilt catalog = %q, %v, want %q", catalog, err, want)
	}
	if got := AgentCatalogRoot("/installed/pair/pi-legion", "rebuilt"); got != "/installed/pair/pi-legion/profiles/rebuilt" {
		t.Fatalf("installing launch lost its selected plugin tree: %q", got)
	}
}
