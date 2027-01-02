//go:build testhooks

package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/visible"
)

func TestMeasureTheListAfterAReconnect(t *testing.T) {
	for i, down := range []time.Duration{0, 500 * time.Millisecond, 3 * time.Second, 12 * time.Second} {
		for _, ticks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d down %s ticks %t", i, down, ticks), func(t *testing.T) {
				proxy := testnats.StartProxy(t, testnats.URL(t))
				client := relayRigClient(t, proxy.URL())
				js, err := testnats.Connect(t, testnats.URL(t)).JetStream()
				if err != nil {
					t.Fatal(err)
				}
				createSyncedBucket(t, js)
				private := privateProjectsFor(config.Service{}, false, client, logging.New("test"), func(string) (string, bool) { return "", false })
				private.refresh(t.Context())
				var every chan time.Time
				if ticks {
					every = make(chan time.Time)
					go func() {
						for {
							select {
							case every <- time.Now():
							case <-t.Context().Done():
								return
							}
						}
					}()
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				go private.run(ctx, every)
				time.Sleep(300 * time.Millisecond)
				before := client.Connection().Stats().Reconnects
				whole := func() bool { list, _ := private.listing(); return list.State == visible.ListWhole }
				t.Logf("whole before the cut: %t", whole())
				cut := time.Now()
				proxy.Cut()
				time.Sleep(down)
				proxy.Restore()
				for !client.Connection().IsConnected() || client.Connection().Stats().Reconnects == before {
					time.Sleep(time.Millisecond)
				}
				back := time.Now()
				for !whole() {
					time.Sleep(time.Millisecond)
				}
				t.Logf("MEASURE down=%s ticks=%t connected again after %s, list whole %s later", down, ticks, back.Sub(cut).Round(time.Millisecond), time.Since(back).Round(time.Millisecond))
			})
		}
	}
}
