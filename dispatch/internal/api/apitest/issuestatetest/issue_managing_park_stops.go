//go:build testhooks

package issuestatetest

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func ManagingStopWriters(t *testing.T, rig *testserver.LegionStatusRig) []apitest.LegionCredential {
	t.Helper()
	person := rig.Credential(t, apitest.LegionBrowserSignIn)
	person.Name = "person"
	controller := rig.ProvenSession(t, apitest.ChildStatusController)
	controller.Name = "controller"
	return []apitest.LegionCredential{person, controller}
}
