//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func newRepairFixtureFrom(t *testing.T, specRoots string, documentClock *clocktest.Fake) testserver.RepairFixture {
	t.Helper()
	return testserver.NewRepairFixtureWith(t, 0, nil, specRoots, documentClock)
}
