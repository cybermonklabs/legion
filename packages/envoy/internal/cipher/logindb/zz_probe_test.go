package logindb_test

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestZZProbeThePools(t *testing.T) {
	address, _ := storetest.Relay(t, storetest.URL(t), "disable", func(ctx context.Context, client, server net.Conn) {
		go func() {
			b := make([]byte, 64<<10)
			for {
				n, err := client.Read(b)
				if err != nil {
					_ = server.Close()
					return
				}
				_, _ = server.Write(b[:n])
			}
		}()
		b := make([]byte, 64<<10)
		for {
			n, err := server.Read(b)
			if err != nil || clock.Real().Sleep(ctx, 20*time.Millisecond) != nil {
				return
			}
			if _, err := client.Write(b[:n]); err != nil {
				return
			}
		}
	})
	login := open(t, address)
	endsPool, err := login.OpenPool("the ended pods", 3, ends.Store{Schema: login.Schema}.PrepareIsEnded)
	require.NoError(t, err)
	t.Cleanup(endsPool.Close)
	holdPool, err := login.OpenPool("the hold", 2, natshold.Store{Schema: login.Schema}.PrepareRead)
	require.NoError(t, err)
	t.Cleanup(holdPool.Close)
	openAll(t, endsPool)
	openAll(t, holdPool)
	for _, row := range []struct {
		name  string
		pool  *pgxpool.Pool
		limit time.Duration
		ask   func(ctx context.Context, n int) error
	}{
		{"ends", endsPool, 200 * time.Millisecond, func(ctx context.Context, n int) error {
			_, err := ends.Store{Pool: endsPool, Schema: login.Schema}.IsEnded(ctx, fmt.Sprint("pod-", n), "account", time.Now())
			return err
		}},
		{"stop", holdPool, natshold.ReadDeadline, func(ctx context.Context, _ int) error {
			_, _, err := natshold.Read(ctx, holdPool, login.Schema)
			return err
		}},
	} {
		for _, count := range []int{1, 10, 40, 60} {
			for round := range 3 {
				before, began := row.pool.Stat(), time.Now()
				type got struct {
					took time.Duration
					err  error
				}
				answers := make(chan got, count)
				for n := range count {
					go func() {
						ctx, cancel := context.WithTimeout(t.Context(), row.limit)
						defer cancel()
						start := time.Now()
						err := row.ask(ctx, n)
						answers <- got{time.Since(start), err}
					}()
				}
				failed, longest := 0, time.Duration(0)
				var example error
				for range count {
					g := <-answers
					longest = max(longest, g.took)
					if g.err != nil {
						failed++
						example = g.err
					}
				}
				after := row.pool.Stat()
				t.Logf("PROBE %s count=%d round=%d failed=%d longest=%s whole=%s emptyAcquires=%d emptyWait=%s canceledAcquires=%d newConns=%d example=%v", row.name, count, round+1, failed, longest.Round(time.Millisecond), time.Since(began).Round(time.Millisecond),
					after.EmptyAcquireCount()-before.EmptyAcquireCount(), (after.EmptyAcquireWaitTime() - before.EmptyAcquireWaitTime()).Round(time.Millisecond), after.CanceledAcquireCount()-before.CanceledAcquireCount(), after.NewConnsCount()-before.NewConnsCount(), example)
				openAll(t, row.pool)
			}
		}
	}
}
