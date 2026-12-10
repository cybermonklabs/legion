package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The role parts come from the label checkout (rolePromptCheckout) in the daemon's normal
// composition order. The existing override leaves the launcher checkout's addressing and other
// launch inputs in charge. It composes a step role's parts, which no tree root changes:
// TestRigDaemonLive refuses rolePromptCheckout for an architect.
func rigOwnWorkPrompt(stateDir, checkout string, token claim.Token, role claim.Role) error {
	composer, err := prompts.New(stateDir)
	if err != nil {
		return err
	}
	parts, err := composer.Compose(role, false)
	if err != nil {
		return err
	}
	for i, file := range parts.RolePromptPaths {
		rel, err := filepath.Rel(filepath.Join(stateDir, "prompts"), file)
		if err != nil {
			return err
		}
		rel = strings.Replace(rel, "shared"+string(filepath.Separator), "roles"+string(filepath.Separator), 1)
		parts.RolePromptPaths[i] = filepath.Join(checkout, "packages", "daemon", "internal", "prompts", rel)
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
	parts := []string{
		"roles/core/common.md", "roles/core/tester.md", "roles/mechanics/headless.md",
		"roles/tester.md", "go/tester.md", "go/worker-common.md",
	}
	for _, part := range parts {
		file := filepath.Join(checkout, "packages", "daemon", "internal", "prompts", part)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(part+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	token := projectTokens(t, "acme")("ACME-1", claim.RoleTester)
	if err := rigOwnWorkPrompt(stateDir, checkout, token, claim.RoleTester); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(rolePromptPath(stateDir, token))
	if want := strings.Join(parts, "\n"); err != nil || string(got) != want {
		t.Fatalf("tester role texts = %q (%v), want %q", got, err, want)
	}
}
