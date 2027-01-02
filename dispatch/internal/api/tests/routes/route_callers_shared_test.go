//go:build testhooks

package routes_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var (
	_ documents.DocumentSocketForTest = (*docs.Service)(nil)
	_ documents.DocumentSocketForTest = callerfixture.CallerDocumentService{}
)

func callerMountRule(mount callerfixture.CallerMount) routing.Caller {
	if mount.Socket {
		return core.DeclaredSocketForTest(mount.Pattern).Caller
	}
	return mount.Route.Caller
}

func daemonRule(kind routing.CallerKind) bool {
	return kind == routing.CallerLegionDaemon || kind == routing.CallerRoleHolderDaemon
}

func TestCallerDaemonMountsMatchRouteRules(t *testing.T) {
	t.Parallel()
	var daemon, plans []string
	for _, mount := range callerfixture.CallerMounts(t) {
		kind := callerMountRule(mount).Kind
		switch {
		case daemonRule(kind):
			daemon = append(daemon, mount.Name())
		case kind == routing.CallerIssuePlan:
			plans = append(plans, mount.Name())
		}
	}
	slices.Sort(daemon)
	if listed := slices.Sorted(slices.Values(callerfixture.CallerDaemonMounts)); !slices.Equal(listed, daemon) {
		t.Errorf("callerDaemonMounts names %v, and the routes whose rule is a Legion daemon's are %v", listed, daemon)
	}
	slices.Sort(plans)
	if listed := slices.Sorted(slices.Values(callerfixture.CallerIssuePlanMounts)); !slices.Equal(listed, plans) {
		t.Errorf("callerIssuePlanMounts names %v, and the routes whose rule is callerIssuePlan are %v", listed, plans)
	}
}
