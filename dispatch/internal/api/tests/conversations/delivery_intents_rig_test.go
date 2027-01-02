//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func relayOutOfItsRetriesOn(
	t *testing.T, database *store.Store, fake *clocktest.Fake, calls *apitest.ListenerCalls, posts ...string,
) {
	t.Helper()
	testserver.RelayOutOfItsRetriesStepping(t, database, func() { apitest.StepListenerWaits(fake, calls) }, posts...)
}
