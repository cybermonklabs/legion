//go:build unix

package main

import (
	"os"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

// stepWriter is a writer of the notification stream over js and the replicas, in that order,
// with a stored-message reader of its own, under tm, for a test that drives its steps itself.
func stepWriter(t *testing.T, js nats.JetStreamContext, url string, tm timing, replicas ...*fakeReplica) *writer {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL()
	}
	stream := natsStream{name: streamName, js: func() nats.JetStreamContext { return js }, get: storedReader(t, url)}
	return newWriter(stream, captureFilters, newClickhouse(urls, "", "", tm), tm)
}
