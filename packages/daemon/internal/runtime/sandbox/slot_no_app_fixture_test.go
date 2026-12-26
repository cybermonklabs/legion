package sandbox

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var deploymentImplementer = claim.Token("legion-legion-legion-208-implementer")

type switchedPlan struct{ defines atomic.Bool }

func (p *switchedPlan) planned(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
	if issue == testTree && role == "checker" && p.defines.Load() {
		return appauth.Planned{Defines: true, Type: plan.TypeImplementation}, nil
	}
	return appauth.Planned{}, nil
}

func checkerSpec(t *testing.T, token claim.Token) runtime.SpawnSpec {
	t.Helper()
	spec := testSpec(t, token, "checker", testTree)
	spec.PlanRole = true
	return spec
}

func droppedCheckerRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	options = append([]rigOption{withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})}, options...)
	return newRig(t, nil, options...)
}

type generationTokens struct {
	refusingOwnerTokens
	lease atomic.Pointer[string]
}

func (g *generationTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "ghs_" + string(app) + "_" + *g.lease.Load() + "_" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

func withPlanAgents(agents map[claim.Agent]claim.Role) rigOption {
	return func(_ *rig, o *Options) { o.Store.(*fakeStore).plan(testTree, agents) }
}
