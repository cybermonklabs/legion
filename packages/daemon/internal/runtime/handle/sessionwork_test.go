package handle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestE1OverlayDoesNotChangeTheRoleOrModel(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prepare := SessionWork{Prompts: composer, ReadRole: func(_ context.Context, _ ghrepo.Repository, base, role string) (string, error) {
		if base != "main" || role != "merger" {
			t.Fatalf("overlay read for %s at %s; want merger at main", role, base)
		}
		return "---\ntype: [ignored]\nmodel: [ignored]\n---\nrole text", nil
	}}
	spec := runtime.SpawnSpec{Role: claim.RoleMerger, Model: "deployment-default", Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
	work := Work{EngineRuntimeHandle: engineevent.EngineRuntimeHandle{Checkout: &engineevent.EngineCheckout{Base: new("main")}}}
	if err := prepare.Compose(t.Context(), &spec, work); err != nil {
		t.Fatal(err)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Model != "deployment-default" || spec.Prompt.RepositoryRole != "role text" ||
		!strings.Contains(prompt, "legion gh pr merge NUMBER --repo REPO --match-head-commit HEAD") {
		t.Fatalf("overlay changed the launch role or model: %+v, %q", spec.Prompt, spec.Model)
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
	work := Work{EngineRuntimeHandle: engineevent.EngineRuntimeHandle{Checkout: &engineevent.EngineCheckout{Base: new("main")}}}
	if err := prepare.Compose(t.Context(), &spec, work); !errors.Is(err, outage) {
		t.Fatalf("Compose returned %v; want the original fetch error", err)
	}
}
