package ends_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestZZLost(t *testing.T) {
	for _, what := range []string{"closed", "silent"} {
		for _, shared := range []bool{false, true} {
			for _, count := range []int{1, 10, 40} {
				var armed atomic.Bool
				dsn := storetest.URL(t)
				parsed, err := url.Parse(dsn)
				require.NoError(t, err)
				address, _ := storetest.Relay(t, dsn, "disable", func(ctx context.Context, client, server net.Conn) {
					go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
					b := make([]byte, 64<<10)
					for {
						n, err := server.Read(b)
						if err != nil || clock.Real().Sleep(ctx, 20*time.Millisecond) != nil {
							return
						}
						if armed.CompareAndSwap(true, false) {
							if what == "silent" {
								<-ctx.Done()
							}
							return
						}
						if _, err := client.Write(b[:n]); err != nil {
							return
						}
					}
				})
				schema := parsed.Query().Get("search_path")
				config, err := pgxpool.ParseConfig(address)
				require.NoError(t, err)
				config.MaxConns, config.MinConns = 3, 3
				config.AfterConnect = ends.Store{Schema: schema}.PrepareIsEnded
				pool, err := pgxpool.NewWithConfig(t.Context(), config)
				require.NoError(t, err)
				s := ends.Store{Pool: pool, Schema: schema}
				var conns []*pgxpool.Conn
				for range 3 {
					c, err := pool.Acquire(t.Context())
					require.NoError(t, err)
					conns = append(conns, c)
				}
				for _, c := range conns {
					c.Release()
				}
				ask := s.IsEnded
				if shared {
					ask = s.IsEndedTogether(2)
				}
				for round := range 3 {
					armed.Store(round == 0)
					failed := make(chan error, count)
					for n := range count {
						go func() {
							ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
							defer cancel()
							_, err := ask(ctx, fmt.Sprint(n), "a", time.Now())
							failed <- err
						}()
					}
					bad, example := 0, error(nil)
					for range count {
						if err := <-failed; err != nil {
							bad++
							example = err
						}
					}
					t.Logf("LOST %s shared=%t count=%d round=%d failed=%d example=%v", what, shared, count, round+1, bad, example)
				}
				go pool.Close()
			}
		}
	}
}
