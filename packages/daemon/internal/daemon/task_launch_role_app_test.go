package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTaskLaunchCredentialsUseTheAuthoredRoleForTheExactIssue(t *testing.T) {
	t.Parallel()
	prompt := "Build the generated client."
	const role claim.Role = "generator"
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Snapshot:   dispatch.WorkflowSnapshot{Issue: "LEGION-209"},
		Definition: dispatch.WorkflowTask{Role: string(role), Type: "implementation", RolePrompt: &prompt},
	})
	apps := roleApps(nil)
	if app, err := apps.Of(ctx, "LEGION-209", role); err != nil || app != appauth.Implement {
		t.Fatalf("authored implementation app = %s, %v, want implementation credentials", app, err)
	}
	for _, scope := range []struct {
		issue string
		role  claim.Role
	}{{"LEGION-210", role}, {"LEGION-209", "other-generator"}} {
		if app, err := apps.Of(ctx, scope.issue, scope.role); !errors.Is(err, appauth.ErrRoleNotDefined) {
			t.Fatalf("app for %s role %s = %s, %v, want the ordinary role lookup", scope.issue, scope.role, app, err)
		}
	}
	if app, err := apps.Of(ctx, "LEGION-209", claim.RoleReviewer); err != nil || app != appauth.Review {
		t.Fatalf("built-in reviewer app = %s, %v, want review credentials", app, err)
	}
}

func TestOutsideTaskCredentialsUseTheSelectedOriginalRepositoryRole(t *testing.T) {
	t.Parallel()
	const issue, team = "SOURCE-1", "TEAM-2"
	const role claim.Role = "source-checker"
	launch := taskLaunchSpec{
		Snapshot: dispatch.WorkflowSnapshot{Issue: issue}, WorkerIssue: team, Outside: true,
		Definition:     dispatch.WorkflowTask{Role: string(role)},
		RepositoryRole: &stepplan.PlanRole{Name: string(role), Type: stepplan.TypeReview},
	}
	apps := roleApps(func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
		return record.PlanRole{Role: string(role), Type: stepplan.TypeImplementation}, true, nil
	})
	ctx := withTaskLaunch(t.Context(), launch)
	if app, err := apps.Of(ctx, team, role); err != nil || app != appauth.Review {
		t.Fatalf("App for the exact original repository role = %s, %v, want review credentials", app, err)
	}
	if app, err := apps.Of(ctx, issue, role); err != nil || app != appauth.Implement {
		t.Fatalf("App for another issue = %s, %v, want the ordinary lookup", app, err)
	}
	launch.RepositoryRole = nil
	ctx = withTaskLaunch(t.Context(), launch)
	if app, err := apps.Of(ctx, team, role); !errors.Is(err, appauth.ErrRoleNotDefined) {
		t.Fatalf("App for the missing outside repository role = %s, %v, want refusal before minting credentials", app, err)
	}
}
