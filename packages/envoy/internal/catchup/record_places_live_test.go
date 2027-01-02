//go:build natslive

package catchup

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestServiceRecordRequestsKeepTheirReadinessAndWritePlaces(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: "KV_" + native.PresenceBucket, Subjects: []string{"$KV." + native.PresenceBucket + ".>"}, Replicas: 3, Storage: nats.FileStorage, AllowDirect: true})
	cluster.AwaitBucket(t, native.PresenceBucket)
	conn := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
	service := &Service{requestPlaces: stores.NewPlaces()}
	for _, kind := range []string{"readiness", "write"} {
		t.Run(kind, func(t *testing.T) {
			limit := stores.ReadShares()[stores.Readiness]
			if kind == "write" {
				limit = 512
			}
			var held []stores.Place
			for range limit {
				var place stores.Place
				var err error
				if kind == "readiness" {
					place, err = service.requestPlaces.Take(t.Context(), stores.Readiness)
				} else {
					place, err = service.requestPlaces.TakeWrite(t.Context(), stores.Readiness)
				}
				require.NoError(t, err)
				held = append(held, place)
			}
			before := conn.Stats().OutMsgs
			_, err := service.lastServiceRecord(testnats.Context(t), conn)
			require.ErrorIs(t, err, stores.ErrNoPlace)
			require.Equal(t, before, conn.Stats().OutMsgs)
			if kind == "write" {
				_, err = service.storeServiceRecord(testnats.Context(t), conn, presence.ServiceRecord{})
				require.ErrorIs(t, err, stores.ErrNoPlace)
				require.Equal(t, before, conn.Stats().OutMsgs)
			}
			for _, place := range held {
				place.Release()
			}
			last, err := service.lastServiceRecord(testnats.Context(t), conn)
			require.NoError(t, err)
			_, err = service.storeServiceRecord(testnats.Context(t), conn, last)
			require.NoError(t, err)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := conn.Stats().OutMsgs
	_, err := service.lastServiceRecord(ctx, conn)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, before, conn.Stats().OutMsgs)
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = service.lastServiceRecord(ctx, conn)
	require.NoError(t, err)
}
