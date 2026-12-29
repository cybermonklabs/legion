package main

// PROBE ONLY (INFRA-9347 ReadAndEdit Postgres sampler; never merged).

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var probeSpaces = regexp.MustCompile(`\s+`)

// probePGSampler samples the server's active backends every 50 ms until the test ends, and prints
// the statements seen active most often: overall, and per 5 s window.
func probePGSampler(t *testing.T, url string) {
	if url == "" {
		fmt.Fprintf(os.Stderr, "PROBE PG no url\n")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "PROBE PG connect: %v\n", err)
		return
	}
	type key struct {
		window int64
		what   string
	}
	counts := map[key]int{}
	var mu sync.Mutex
	samples := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			rows, err := conn.Query(ctx, `select coalesce(backend_type, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 600)
				from pg_stat_activity where state = 'active' and pid <> pg_backend_pid()`)
			if err != nil {
				continue
			}
			window := time.Now().UTC().Unix() / 5 * 5
			var seen []string
			for rows.Next() {
				var bt, wt, we, q string
				if rows.Scan(&bt, &wt, &we, &q) != nil {
					continue
				}
				q = probeSpaces.ReplaceAllString(q, " ")
				if len(q) > 200 {
					q = q[:200]
				}
				seen = append(seen, bt+" | "+wt+"/"+we+" | "+q)
			}
			rows.Close()
			mu.Lock()
			samples++
			for _, what := range seen {
				counts[key{window, what}]++
			}
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = conn.Close(context.Background())
		mu.Lock()
		defer mu.Unlock()
		top := func(label string, m map[string]int, n int) {
			type kv struct {
				k string
				v int
			}
			var list []kv
			sum := 0
			for k, v := range m {
				list = append(list, kv{k, v})
				sum += v
			}
			sort.Slice(list, func(i, j int) bool { return list[i].v > list[j].v })
			if len(list) > n {
				list = list[:n]
			}
			fmt.Fprintf(os.Stderr, "PROBE PG %s active-samples=%d\n", label, sum)
			for _, e := range list {
				fmt.Fprintf(os.Stderr, "PROBE PG %s %5d %s\n", label, e.v, e.k)
			}
		}
		all := map[string]int{}
		windows := map[int64]map[string]int{}
		for k, v := range counts {
			all[k.what] += v
			if windows[k.window] == nil {
				windows[k.window] = map[string]int{}
			}
			windows[k.window][k.what] += v
		}
		fmt.Fprintf(os.Stderr, "PROBE PG %s samples=%d every 50ms\n", t.Name(), samples)
		top("all", all, 40)
		var ws []int64
		for w := range windows {
			ws = append(ws, w)
		}
		sort.Slice(ws, func(i, j int) bool { return ws[i] < ws[j] })
		for _, w := range ws {
			top("w"+time.Unix(w, 0).UTC().Format("15:04:05"), windows[w], 8)
		}
	})
}
