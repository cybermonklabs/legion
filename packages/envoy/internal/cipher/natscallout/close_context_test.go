//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCloseContextDeadlineLeavesShutdownJoinable(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := startPatientCallout(t, keys)
	session := newSession(t, "ses_held", 15*time.Minute)
	fake := clocktest.New(time.Now())
	decide, entered, release := holdingDecision(session)
	service := startService(t, url, keys, Deps{Clock: fake, Introspect: introspector(session)}, decide)
	t.Cleanup(release)
	conn := hubConn(t, service)

	client := connectSessionInBackground(t, url, session)
	testwait.Receive(t, "the authorization decision to be held", entered)

	ctx, cancel := fake.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- service.CloseContext(ctx) }()
	testwait.UntilBeforeAnswer(t, "shutdown to reach the admitted work join", "CloseContext", first, func() (bool, bool) {
		service.deliveryMu.Lock()
		defer service.deliveryMu.Unlock()
		return service.deliveryEnded, service.deliveryEnded
	})
	fake.Advance(time.Millisecond)
	require.ErrorIs(t, testwait.Receive(t, "the shutdown wait to expire with the decision held", first), context.DeadlineExceeded)
	require.False(t, conn.IsClosed(), "the callout connection closed with an admitted decision still held")

	release()
	require.NoError(t, service.CloseContext(testwait.Context(t)))
	require.True(t, conn.IsClosed(), "shutdown returned before the callout connection closed")
	require.NoError(t, testwait.Receive(t, "the admitted client's result", client))
	require.NoError(t, service.CloseContext(ctx), "the completed shutdown should be observable even with an expired context")
}
