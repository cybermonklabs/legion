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
			spec := runtime.SpawnSpec{Role: claim.RoleImplementer, Session: runtime.SessionStart{Role: "implementer", Mode: "a2", RuntimeHandle: "handle"}}
			const content = "the plan role's work rules"
			work := Work{EngineRuntimeHandle: engineevent.EngineRuntimeHandle{
				RoleDefinition: &engineevent.EnginePlanRole{Type: row.roleType, Model: row.model, Prompt: content}, Model: row.requestModel,
			}}
			err := resolver.Compose(t.Context(), &spec, work)
			if row.want == "" {
				if !errors.Is(err, runtime.ErrRoleUnavailable) {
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

func TestRoleFileFrontMatterControlsTheLaunch(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		kind, model string
		refuse      bool
	}{
		{kind: "implementation", model: "listed"},
		{kind: "unlisted-role", model: "listed", refuse: true},
		{kind: "implementation", model: "unlisted-model", refuse: true},
	} {
		t.Run(test.kind+"/"+test.model, func(t *testing.T) {
			prepare := SessionWork{Prompts: composer, Models: []string{"listed"}, ReadRole: func(context.Context, ghrepo.Repository, string, string) (string, error) {
				return "---\ntype: " + test.kind + "\nmodel: " + test.model + "\n---\nrole text", nil
			}}
			spec := runtime.SpawnSpec{Role: claim.RoleImplementer, Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
			work := Work{EngineRuntimeHandle: engineevent.EngineRuntimeHandle{RuntimeHandle: "handle", Checkout: &engineevent.EngineCheckout{Base: new("main")}}}
			err := prepare.Compose(t.Context(), &spec, work)
			if test.refuse {
				if !errors.Is(err, runtime.ErrRoleUnavailable) || len(spec.Prompt.RolePromptPaths) != 0 {
					t.Fatalf("invalid role file did not refuse launch: %v", err)
				}
				return
			}
			if err != nil || spec.Model != test.model || spec.Prompt.RepositoryRole != "role text" || len(spec.Prompt.RolePromptPaths) == 0 {
				t.Fatalf("valid role file was not applied: model=%q role=%q err=%v", spec.Model, spec.Prompt.RepositoryRole, err)
			}
		})
	}
}
