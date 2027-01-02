//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"PUT /api/v2/settings/delivery": func(*testing.T, *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/settings/delivery", Body: callerDeliveryBody()}
	},
})

func callerDeliveryBody() map[string]any {
	return map[string]any{
		"deploy_repo": callerArchRepo, "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{"octocat"},
	}
}
