package handle

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestOverlayDoesNotChangeTheRoleOrModel(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prepare := SessionWork{Prompts: composer, ReadRole: func(_ context.Context, _ ghrepo.Repository, base, role string) (string, error) {
		if base != "main" || role != "merger" {
			t.Fatalf("overlay read for %s at %s; want merger at main", role, base)
		}
		return "---\ntype: implementation\nmodel: other-model\n---\nrole text", nil
	}}
	spec := runtime.SpawnSpec{Role: claim.RoleMerger, Model: "deployment-default", Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
	work := Work{Checkout: &engineevent.EngineCheckout{Base: new("main")}}
	if err := prepare.Compose(t.Context(), &spec, work); err != nil {
		t.Fatal(err)
	}
	want, err := composer.ForMode("a2").Compose(claim.RoleMerger, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Role != claim.RoleMerger || spec.Model != "deployment-default" || spec.Prompt.RepositoryRole != "role text" ||
		!slices.Equal(spec.Prompt.RolePromptPaths, want.RolePromptPaths) {
		t.Fatalf("overlay changed the launch role or model: %+v, %q", spec.Prompt, spec.Model)
	}
}

func TestWorkCompositionKeepsBackendPromptParts(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prepare := SessionWork{Prompts: composer}
	backend := composer.Part("claude-mechanics.md")
	spec := runtime.SpawnSpec{Role: claim.RoleMerger, Session: runtime.SessionStart{Mode: "a2"},
		Prompt: runtime.PromptParts{RolePromptPaths: []string{backend}}}
	if err := prepare.Compose(t.Context(), &spec, Work{}); err != nil {
		t.Fatal(err)
	}
	role, err := composer.ForMode("a2").Compose(claim.RoleMerger, false)
	if err != nil {
		t.Fatal(err)
	}
	want := append(role.RolePromptPaths, backend)
	if !slices.Equal(spec.Prompt.RolePromptPaths, want) {
		t.Errorf("composed role paths = %q, want %q", spec.Prompt.RolePromptPaths, want)
	}
}

func TestOverlayReadErrorReachesTheLaunch(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outage := errors.New("overlay fetch interrupted")
	prepare := SessionWork{Prompts: composer, ReadRole: func(context.Context, ghrepo.Repository, string, string) (string, error) {
		return "", outage
	}}
	spec := runtime.SpawnSpec{Role: claim.RoleImplementer, Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
	work := Work{Checkout: &engineevent.EngineCheckout{Base: new("main")}}
	if err := prepare.Compose(t.Context(), &spec, work); !errors.Is(err, outage) {
		t.Fatalf("Compose returned %v; want the original fetch error", err)
	}
}
