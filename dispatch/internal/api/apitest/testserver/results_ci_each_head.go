//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

func HoldCIReadBounds(t *testing.T, served *api.ServerForTest) *apitest.CiReadBounds {
	t.Helper()
	bounds := &apitest.CiReadBounds{Ended: make(chan struct{}, 64)}
	before := (*api.ServerCiReadHoldForTest(served))
	(*api.ServerCiReadHoldForTest(served)) = bounds.Bound
	testcleanup.Add(t, func() { (*api.ServerCiReadHoldForTest(served)) = before })
	return bounds
}
