//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// HoldAfterTheNextDeliveryCommit holds the next request that commits a delivery right after that commit, until release or
// the end of the test. committed closes once the request is held.
func HoldAfterTheNextDeliveryCommit(t *testing.T, served *api.ServerForTest) (committed <-chan struct{}, release func()) {
	t.Helper()
	hook, committed, release := apitest.HoldRoom(t, "after the commit")
	*api.ServerAfterDeliveryCommitForTest(served) = func(context.Context, core.DeliveryWriteForTest) { hook("after the commit") }
	return committed, release
}
