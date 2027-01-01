package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A cluster listener answers Dispatch's question about a session mailbox's floor. An edge listener,
// a host listener and the listener beside Dispatch hold no session consumer's calls, so they leave
// the question unanswered.
func TestOnlyAClusterListenerAnswersTheHistoricalMailboxFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cfg     config.Service
		edge    *edgeGrant
		answers bool
	}{
		{name: "cluster", answers: true},
		{name: "edge", edge: &edgeGrant{}},
		{name: "host", cfg: config.Service{HostListener: true}},
		{name: "beside Dispatch", cfg: config.Service{NoSessionConsumerGrant: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			_, url := testnats.Start(t)
			bustest.ProvisionURL(t, url, 1)
			listener := bustest.Client(t, url, answeredClient(t)...)
			floor, err := serveHistoricalMailFloor(ctx, row.cfg, row.edge, listener)
			require.NoError(t, err)
			require.Equal(t, row.answers, floor != nil)
			if floor != nil {
				t.Cleanup(func() { _ = floor.Unsubscribe() })
				require.NoError(t, listener.Conn.FlushWithContext(ctx))
			}

			dispatch := bustest.Client(t, url, answeredClient(t)...)
			streamID, err := dispatch.StreamID(ctx)
			require.NoError(t, err)
			answer, err := dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{
				StreamID: streamID, SessionID: "ses_floor_start", Last: 1,
			})
			if !row.answers {
				require.ErrorIs(t, err, bus.ErrHistoricalMailFloorUnanswered)
				return
			}
			require.NoError(t, err)
			name, ok := bus.SessionConsumerName("ses_floor_start")
			require.True(t, ok)
			require.Equal(t, bus.HistoricalMailboxFloor{Source: "missing", Name: name}, answer)
		})
	}
}
