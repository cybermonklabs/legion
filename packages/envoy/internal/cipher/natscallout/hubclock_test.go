//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTheHubClockDropsOnlyRequestsTheHubHasGivenUpOn(t *testing.T) {
	t.Parallel()
	const lifetime = 2
	arrived := time.Now()
	for name, row := range map[string]struct {
		earlier      *hubReading
		server       string
		waited       time.Duration
		sinceEarlier time.Duration
		gaveUp       bool
	}{
		"a request read as it arrives":                             {gaveUp: false},
		"a request that waited here inside its lifetime":           {waited: lifetime * time.Second, gaveUp: false},
		"a request that waited here past its lifetime":             {waited: 5 * time.Second, gaveUp: true},
		"a request held before it arrived, which an earlier shows": {earlier: &hubReading{issued: 1000, at: arrived}, sinceEarlier: 6 * time.Second, gaveUp: true},
		"the same hold seen from another server's earlier request": {earlier: &hubReading{issued: 1000, at: arrived}, server: "other", sinceEarlier: 6 * time.Second, gaveUp: false},
		"an earlier request from the same second, read at once":    {earlier: &hubReading{issued: 1000, at: arrived}, sinceEarlier: 0, gaveUp: false},
		"an earlier request older than the window":                 {earlier: &hubReading{issued: 1000, at: arrived.Add(-2 * hubReadingWindow)}, sinceEarlier: 2*hubReadingWindow + 6*time.Second, gaveUp: false},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newHubClock()
			server := row.server
			if server == "" {
				server = "hub"
			}
			read := arrived
			if row.earlier != nil {
				require.False(t, clock.gaveUp("hub", row.earlier.issued, row.earlier.issued+lifetime, row.earlier.at, row.earlier.at))
				read = row.earlier.at.Add(row.sinceEarlier)
			}
			issued := int64(1000)
			gaveUp := clock.gaveUp(server, issued, issued+lifetime, read.Add(-row.waited), read)
			require.Equal(t, row.gaveUp, gaveUp)
		})
	}
}
