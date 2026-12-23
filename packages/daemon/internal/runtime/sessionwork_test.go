package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
)

func TestRuntimeOverlayAtBaseCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := fixturegit.Isolated(t, t.TempDir())
	run.Run(dir, fixturegit.InitWorkTree("", "main")...)
	role := filepath.Join(dir, ".legion", "roles", "implementer.md")
	if err := os.MkdirAll(filepath.Dir(role), 0o700); err != nil {
		t.Fatal(err)
	}
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile(role, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		run.Run(dir, "git", "add", ".legion/roles/implementer.md")
		run.Run(dir, "git", "commit", "--quiet", "-m", text)
		return run.Run(dir, "git", "rev-parse", "HEAD")
	}
	base := commit("base instructions")
	branch := commit("untrusted issue-head instructions")
	run.Run(dir, "git", "update-ref", "refs/remotes/origin/main", base)
	for _, test := range []struct{ ref, want string }{
		{"main", "base instructions"},
		{branch, "untrusted issue-head instructions"},
	} {
		got, err := roleAtBase(t.Context(), dir, test.ref, "implementer")
		if err != nil || got.Text != test.want {
			t.Fatalf("overlay at %s = %q, %v; want %q", test.ref, got.Text, err, test.want)
		}
	}
}

func TestRuntimeRoleAndModelDefaults(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver := SessionWork{Prompts: composer, Models: []string{"listed", "requested"}}
	for _, row := range []struct {
		name, roleType, model, want string
		requestModel                *string
	}{
		{name: "known type and listed model", roleType: "implementation", model: "listed", want: "listed"},
		{name: "unknown type", roleType: "missing", model: "listed"},
		{name: "unlisted model", roleType: "implementation", model: "unknown"},
		{name: "requested model takes precedence", roleType: "implementation", model: "listed", want: "requested", requestModel: new("requested")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			spec := SpawnSpec{Role: claim.RoleImplementer, Session: SessionStart{Role: "implementer", Mode: "a2", RuntimeHandle: "handle"}}
			const content = "the plan role's work rules"
			work := handle.Work{RoleDefinition: &engineevent.EnginePlanRole{Type: row.roleType, Model: row.model, Prompt: content}, Model: row.requestModel}
			err := resolver.Compose(t.Context(), &spec, work, "")
			if row.want == "" {
				if !errors.Is(err, ErrRoleUnavailable) {
					t.Fatalf("prompt prepared: %v; want role_unavailable", err)
				}
				return
			}
			if err != nil || spec.Model != row.want || !strings.Contains(spec.Prompt.RepositoryRole, content) {
				t.Fatalf("prompt = %+v, %v; want %s and its role", spec.Prompt, err, row.want)
			}
		})
	}
}
