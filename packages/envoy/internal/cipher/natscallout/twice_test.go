//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

type twiceDecision struct {
	broker int
	at     time.Time
}

// TestTwiceALostHubConnectionInASmallWave signs clients in, each with one connection and one name of its own, at a
// hub with two brokers. The hub connection of the first broker is cut during the wave. The first decision of a client
// waits before it answers and the later ones do not, so the copy in the admitted user's name says which answer
// the hub took.
func TestTwiceALostHubConnectionInASmallWave(t *testing.T) {
	const (
		clients   = 800
		every     = 5 * time.Millisecond
		cutAfter  = time.Second
		firstWait = 300 * time.Millisecond
	)
	for _, row := range []struct {
		hub  string
		cut  bool
		many bool
	}{{"none", true, true}, {"none", false, false}, {"none-queued", true, false}} {
		t.Run(fmt.Sprintf("%s cut=%t", row.hub, row.cut), func(t *testing.T) {
			files := newLevelFiles(t)
			files.unleveled = row.hub
			server, url := testnats.StartConfig(t, "jetstream {}\n"+files.text(t, noLevel, false), []string{"-js"}, false, testnats.AwaitSeed(files.readySeed))
			var mu sync.Mutex
			decisions := map[string][]twiceDecision{}
			var brokers []*Service
			var proxies []*testnats.Proxy
			for index := range 2 {
				proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(100*time.Millisecond))
				decide := func(ctx context.Context, _ Deps, _ []config.NATSService, req Request) (Decision, error) {
					mu.Lock()
					decisions[req.User] = append(decisions[req.User], twiceDecision{index, time.Now()})
					number := len(decisions[req.User])
					mu.Unlock()
					if number == 1 {
						select {
						case <-time.After(firstWait):
						case <-ctx.Done():
						}
					}
					return Decision{
						Name:    fmt.Sprintf("%s%s-copy%d", sessionNamePrefix, req.User, number),
						Grant:   natsgrant.Permissions{Publish: []string{"client.>"}, Subscribe: []string{"_INBOX.>"}},
						Expires: time.Now().Add(time.Hour),
					}, nil
				}
				brokers = append(brokers, startServiceWith(t, serviceSettings(t, proxy.URL(), files.keys), Deps{Metrics: NewMetrics(metrics.New())}, decide))
				proxies = append(proxies, proxy)
			}

			var wave sync.WaitGroup
			failures := map[string]int{}
			var cutAt time.Time
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for index := range clients {
				<-ticker.C
				if row.cut && index == int(cutAfter/every) {
					cutAt = time.Now()
					proxies[0].Cut()
					proxies[0].Restore()
				}
				wave.Go(func() {
					client, err := nats.Connect(url, levelClient(fmt.Sprintf("client-%d", index))...)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						failures[err.Error()]++
						return
					}
					t.Cleanup(client.Close)
				})
			}
			wave.Wait()
			time.Sleep(2 * time.Second)

			var connz natsserver.Connz
			readMonitor(t, server, "/connz?auth=1&limit=4096", &connz)
			mu.Lock()
			defer mu.Unlock()
			taken, takenOfMany := map[string]int{}, map[string]int{}
			for _, connection := range connz.Conns {
				_, number, ok := strings.Cut(connection.AuthorizedUser, "-copy")
				if !ok {
					continue
				}
				taken["copy "+number]++
				if len(decisions[connection.Name]) > 1 {
					takenOfMany["copy "+number]++
				}
			}
			byNumber, byBrokers, total := map[int]int{}, map[string]int{}, 0
			var first, last time.Duration
			for index := range clients {
				made := decisions[fmt.Sprintf("client-%d", index)]
				byNumber[len(made)]++
				total += len(made)
				if len(made) < 2 {
					continue
				}
				who := ""
				for _, d := range made {
					who += fmt.Sprint(d.broker)
				}
				byBrokers[who]++
				after := made[0].at.Sub(cutAt)
				if first == 0 || after < first {
					first = after
				}
				last = max(last, after)
			}
			epoch, connected, _ := brokers[0].hub.Connection()
			t.Logf("TWICE hub=%s cut=%t clients=%d decisions=%d clients-by-number-of-decisions=%v who-decided-the-many=%v the-many-after-the-cut=%s..%s clients-in-by-copy=%v of-the-many=%v failures=%v broker-0-new-connections=%d connected=%t",
				row.hub, row.cut, clients, total, byNumber, byBrokers, first, last, taken, takenOfMany, failures, epoch, connected)
			if row.cut {
				require.Positive(t, epoch, "the first broker's hub connection was not lost")
			}
			if row.many {
				require.Less(t, byNumber[0]+byNumber[1], clients, "no client was decided more than once")
			} else {
				require.Equal(t, clients, byNumber[0]+byNumber[1], "clients were decided more than once")
			}
		})
	}
}
