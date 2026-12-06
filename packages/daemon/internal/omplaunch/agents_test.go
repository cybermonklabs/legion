package omplaunch

import (
	"path/filepath"
	"testing"
)

func TestAgentCatalogAlwaysRootsRebuiltInTheInstalledPlugin(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home}
	catalog, err := InstalledAgentCatalog(env, home)
	want := filepath.Join(home, ".omp", "plugins", "node_modules", "@sjawhar", "pi-legion", "profiles", "rebuilt")
	if err != nil || catalog != want {
		t.Fatalf("rebuilt catalog = %q, %v, want %q", catalog, err, want)
	}
	if got := AgentCatalogRoot("/installed/pair/pi-legion"); got != "/installed/pair/pi-legion/profiles/rebuilt" {
		t.Fatalf("installing launch lost its selected plugin tree: %q", got)
	}
}
