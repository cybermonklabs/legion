package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/plan"

// checkerDeployment is Legion's own roles of a step and checker, a role of the deployment of the
// type testing.
func checkerDeployment() plan.Deployment {
	roles := plan.BuiltinRoles()
	roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	return plan.Deployment{Roles: roles}
}
