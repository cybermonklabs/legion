package daemon

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The raw role parts come from the label checkout (rolePromptCheckout), then the daemon's normal
// section composer assembles them in claim-local snapshots, separate from the launcher's catalog.
// The existing override leaves the launcher checkout's addressing and other launch inputs in
// charge. It composes a step role's parts, which no tree root changes: TestRigDaemonLive refuses
// rolePromptCheckout for an architect.
func rigOwnWorkPrompt(stateDir, checkout string, token claim.Token, role claim.Role) error {
	composer, err := prompts.NewFromDirectory(
		filepath.Join(stateDir, "prompts", "rig-role-texts", string(token)),
		filepath.Join(checkout, "packages", "daemon", "internal", "prompts", "roles"),
	)
	if err != nil {
		return err
	}
	parts, err := composer.Compose(role, false)
	if err != nil {
		return err
	}
	body, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths})
	if err != nil {
		return err
	}
	return os.WriteFile(rolePromptPath(stateDir, token), []byte(body), 0o600)
}

func TestRigOwnWorkUsesRoleTextCheckout(t *testing.T) {
	t.Parallel()
	stateDir, checkout := t.TempDir(), t.TempDir()
	launcher, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	launcherParts, err := launcher.Compose(claim.RoleTester, false)
	if err != nil {
		t.Fatal(err)
	}
	launcherPath := launcherParts.RolePromptPaths[0]
	launcherBody, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	sections := []string{"Principles", "Workflow", "Working with Legion"}
	// Use the launcher's catalog only for its raw part names, never for authored text or the
	// expected composition. Plant section markers as prompts.syntheticParts does.
	catalog := os.DirFS(filepath.Join(stateDir, "prompts", "roles"))
	if err := fs.WalkDir(catalog, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "composed" {
			return fs.SkipDir
		}
		if entry.IsDir() {
			return nil
		}
		title, heading := "# ", "## "
		if name == "pod.md" || name == "core/common.md" {
			title, heading = "## ", "### "
		}
		var part strings.Builder
		part.WriteString(title + name + "\n")
		for _, section := range sections {
			fmt.Fprintf(&part, "\n%s%s\n\nlabel-checkout %s in %s\n", heading, section, name, section)
		}
		file := filepath.Join(checkout, "packages", "daemon", "internal", "prompts", "roles", name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(part.String()), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, "acme")("ACME-1", claim.RoleTester)
	if err := rigOwnWorkPrompt(stateDir, checkout, token, claim.RoleTester); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(rolePromptPath(stateDir, token))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	section := ""
	for _, line := range strings.Split(string(body), "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			section = heading
		} else if line != "" && !strings.HasPrefix(line, "#") {
			got = append(got, section+": "+line)
		}
	}
	parts := []string{"core/tester.md", "tester.md", "pod.md", "core/common.md"}
	var want []string
	for _, section := range sections {
		for _, part := range parts {
			want = append(want, section+": label-checkout "+part+" in "+section)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("tester role texts by section = %q, want selected-checkout parts in order %q", got, want)
	}
	if title, _, _ := strings.Cut(string(body), "\n"); title != "# core/tester.md" {
		t.Errorf("tester role title = %q, want the selected craft part's title", title)
	}
	if got, err := os.ReadFile(launcherPath); err != nil || !slices.Equal(got, launcherBody) {
		t.Errorf("launcher prompt snapshot changed: %v", err)
	}
}
