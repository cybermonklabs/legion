package bundle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
)

func TestSkillCatalogRequiresOnlyBundleSkillMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "installed")
	write(t, path, manifestPath, `{"name":"installed","hooks":"missing-hooks.json","mcpServers":"missing-servers.json"}`)
	skillPath := write(t, path, "skills/inspect/SKILL.md", "---\nname: inspect\ndescription: Inspect the input.\n---\nUse the read tool.\n")
	if _, err := LoadBundle(path, filepath.Join(root, "data")); err == nil || !strings.Contains(err.Error(), "missing-hooks.json") || !strings.Contains(err.Error(), "missing-servers.json") {
		t.Fatalf("full bundle load returned %v despite missing its executable configuration", err)
	}
	index := InstalledSkillIndex("", []string{path})
	skills, err := index(agentdef.Definition{}, "", false)
	if err != nil || len(skills) != 1 || skills[0].Name != "installed:inspect" || skills[0].Path != skillPath || skills[0].Description != "Inspect the input." {
		t.Fatalf("loaded skill metadata = %+v, %v", skills, err)
	}
	skills, err = index(agentdef.Definition{Bundles: []string{}}, "", false)
	if err != nil || len(skills) != 0 {
		t.Fatalf("an explicit empty selection returned %+v, %v", skills, err)
	}
	if _, err := index(agentdef.Definition{Bundles: []string{"installed"}}, "", true); err == nil || !strings.Contains(err.Error(), "not allowed in a client definition") {
		t.Fatalf("client selection answered %v", err)
	}
}

func TestSkillCatalogRefusesAWorkspaceBundleThroughAnAlias(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	root := filepath.Join(workspace, "plugin")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "plugin-link")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	index := InstalledSkillIndex("", []string{alias})
	if skills, err := index(agentdef.Definition{}, workspace, false); err == nil || !strings.Contains(err.Error(), "inside workspace") || len(skills) != 0 {
		t.Fatalf("workspace metadata = %+v, %v", skills, err)
	}
}
