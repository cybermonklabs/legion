//go:build unix

package natscallout

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A replica that closes logs what it counted since its last line. The reporter writes a kind's
// line at most once a logInterval, and Close "waits for its last report" (reportWhileRunning); at
// 2da040012c that last report kept to the interval as well, so everything a replica refused or
// dropped in the minute before it stopped was never logged: on a rolling restart after a storm,
// the minute an operator reads the log for. Each row waits for its first line, then sends each
// later request only once the replica has counted the one before it: the drops row's bounds of
// zero make the subscription's pending limit one request, so two sent together could lose one to
// nats.go (pending_limit) rather than to the bounds. The clients' own waits for the hub still
// overlap, each on a goroutine of its own. Close must then write one more line naming the two
// counted after the first, and each of the three clients is refused.
func TestAClosingReplicaLogsWhatItCountedSinceItsLastLine(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		waitingBound, refusingBound int
		line, count                 string
	}{
		// Connections holding no credential, each refused in a decision slot.
		"refusals": {maxWaiting, maxRefusing, "refused NATS connections", "no_credential=2"},
		// Requests past both bounds, each dropped unanswered.
		"drops": {0, 0, "dropped authorization requests", "past_bounds=2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			var url string
			if name == "drops" {
				_, url = startQuickCalloutServer(t, keys)
			} else {
				_, url = testnats.StartWithCalloutServer(t, keys)
			}
			log := &logtest.Buffer{}
			registry := metrics.New()
			deps := Deps{Log: slog.New(slog.NewTextHandler(log, nil)), Metrics: NewMetrics(registry)}
			service := startTuned(t, url, keys, deps, Decide,
				replicaWaitingBound(row.waitingBound), replicaRefusingBound(row.refusingBound), replicaLiveness(20*time.Millisecond, 10*time.Second))
			connect := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(5*time.Second))
					if err == nil {
						nc.Close()
					}
					result <- err
				}()
				return result
			}

			results := [3]<-chan error{connect()}
			testwait.Until(t, "the first report line", func() (string, bool) {
				lines := log.Lines(row.line)
				return lines, lines != ""
			})
			for i := 1; i < len(results); i++ {
				results[i] = connect()
				testwait.Until(t, "the request counted before sending another or closing", func() (int, bool) {
					n := 0
					if name == "drops" {
						n = pastBoundsDrops(t, registry)
					} else {
						n = refusedFor(t, registry, labelNoCredential)
					}
					return n, n == i+1
				})
			}
			service.Close()
			lines := log.Lines(row.line)
			require.Equal(t, 2, strings.Count(lines, row.line),
				"the replica closed without logging the two it counted after its first line:\n%s", lines)
			require.Contains(t, lines, row.count)
			for _, result := range results {
				require.ErrorIs(t, testwait.Receive(t, "client refusal", result), nats.ErrAuthorization)
			}
		})
	}
}
