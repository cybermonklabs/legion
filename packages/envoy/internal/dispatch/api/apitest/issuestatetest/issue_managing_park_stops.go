//go:build testhooks

package issuestatetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func ManagingStopWriters(t *testing.T, rig *testserver.LegionStatusRig) []apitest.LegionCredential {
	t.Helper()
	person := rig.Credential(t, apitest.LegionBrowserSignIn)
	person.Name = "person"
	controller := rig.ProvenSession(t, apitest.ChildStatusController)
	controller.Name = "controller"
	return []apitest.LegionCredential{person, controller}
}
