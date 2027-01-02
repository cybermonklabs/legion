//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
)

func newDriveWorld(t *testing.T) *routedrives.DriveWorld {
	t.Helper()
	world := routedrives.NewDriveRigServing(t, apptest.RegisterModules)
	world.Seed(t)
	world.SeedReportReads(t)
	world.SeedWorkflowReads(t)
	world.SeedOutsideGrantRead(t)
	testserver.AwaitSettledDocuments(t, world.Raw)
	world.As(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	world.Tracer.Checked = world.Tracer.Count()
	world.Tracer.CheckGaps = true
	return world
}
