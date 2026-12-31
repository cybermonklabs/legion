package daemon

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTaskLaunchCredentialsUseTheAuthoredRoleForTheExactIssue(t *testing.T) {
	t.Parallel()
	prompt := "Build the generated client."
	const role claim.Role = "generator"
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Snapshot:   dispatch.WorkflowSnapshot{Issue: "LEGION-209"},
		Definition: report.AttemptPlanTask{Role: string(role), Type: "implementation", RolePrompt: &prompt},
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
