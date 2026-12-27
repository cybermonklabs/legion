package codexacp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestTheImageInstallsTheAdapterWhoseShapesAreRecorded(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "docker", "codex-acp", "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct {
			Version   string `json:"version"`
			Integrity string `json:"integrity"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	adapter := lock.Packages["node_modules/@agentclientprotocol/codex-acp"]
	if adapter.Version != Pinned || adapter.Integrity == "" {
		t.Fatalf("the image installs codex-acp %q (integrity %q), and testdata holds the shapes of %s", adapter.Version, adapter.Integrity, Pinned)
	}
}
