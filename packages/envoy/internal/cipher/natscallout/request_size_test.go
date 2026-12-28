//go:build unix

package natscallout

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALargeRequestIsDroppedBesideASignIn writes a CONNECT line by hand, close to the longest that
// nats-server takes, whose name is of a character that JSON escapes to six bytes: nats-server writes the
// name into the request twice, about 1 MiB. nats.go would escape the name itself, past the line's limit.
func TestALargeRequestIsDroppedBesideASignIn(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := startPatientCallout(t, keys)
	registry := metrics.New()
	valid := newSession(t, "ses_valid", 15*time.Minute)
	startTuned(t, url, keys, Deps{Introspect: introspector(valid), Metrics: NewMetrics(registry)}, Decide)

	client, err := net.Dial("tcp", strings.TrimPrefix(url, "nats://"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	answers := bufio.NewReader(client)
	info, err := answers.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(info, "INFO "), info)
	_, err = fmt.Fprintf(client, `CONNECT {"name":"%s","user":"nobody","pass":"none","protocol":1}`+"\r\nPING\r\n", strings.Repeat("<", 60<<10))
	require.NoError(t, err)

	answered := make(chan string, 1)
	go func() {
		line, _ := answers.ReadString('\n')
		answered <- line
	}()
	testwait.Until(t, "the large request to be dropped and counted", func() (int, bool) {
		select {
		case line := <-answered:
			t.Fatalf("the hub answered the client of the large request: %q", line)
		default:
		}
		dropped := droppedFor(t, registry, dropTooLarge)
		return dropped, dropped == 1
	})
	_, err = connectSession(t, url, valid, nil)
	require.NoError(t, err)
}
