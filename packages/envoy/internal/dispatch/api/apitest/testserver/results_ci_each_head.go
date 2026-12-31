//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func HoldCIReadBounds(t *testing.T, served *api.ServerForTest) *apitest.CiReadBounds {
	t.Helper()
	bounds := &apitest.CiReadBounds{Ended: make(chan struct{}, 64)}
	before := (*api.ServerCiReadHoldForTest(served))
	(*api.ServerCiReadHoldForTest(served)) = bounds.Bound
	testcleanup.Add(t, func() { (*api.ServerCiReadHoldForTest(served)) = before })
	return bounds
}
