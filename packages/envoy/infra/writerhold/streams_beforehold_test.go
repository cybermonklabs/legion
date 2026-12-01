package writerhold

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// A --daemon-consumer's filters are the daemon's consumer's, read as it declares them, and an empty
// filter between, before or after its commas is a usage error (2) naming the flag, before anything
// opens: as a filter of the declared shape it would make the daemon's real consumer, whose filters
// hold no empty one, read as undeclared, and the census would delete it (CONSUMER.DELETE). The
// control is daemonShapes as it stood, which split the filters keeping each empty part, and the
// census went on to open the broker's routes.
func TestAnEmptyDaemonConsumerFilterIsAUsageError(t *testing.T) {
	opened := false
	deps := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
		opened = true
		return nil, errors.New("the broker's routes, which a usage error never opens")
	}}
	for _, filters := range []string{"notifications.a.>,,notifications.b.>", "notifications.a.>,", ",notifications.a.>"} {
		t.Run(filters, func(t *testing.T) {
			args := append([]string{"census", "--reason", "r", "--nats", "nats://127.0.0.1:1", "--minters-job", "m",
				"--probe-token-file", "/dev/null", "--replicas", "3", "--daemon-consumer", "legion-p=" + filters}, commonArgs...)
			var stdout, stderr bytes.Buffer
			code := StreamsCommandOn(context.Background(), args, &stdout, &stderr, deps)
			require.Equal(t, 2, code, "a --daemon-consumer with an empty filter: %s%s", stdout.String(), stderr.String())
			require.Contains(t, stderr.String(), "--daemon-consumer")
			require.False(t, opened, "the census opened the broker's routes")
		})
	}
}

// A census checks, before it sets or takes any hold, what needs no write: that this build passes it
// its three readers (CensusReaders: the recorded session consumers, the recorded fresh names and
// the daemon stores' stream-id writer, none of which cmd/envoy-infra passes yet), and that its
// --family values, when it is given any, are the cutover rows' families. Either failing is UNKNOWN
// (2) with the row as it was: no hold prepared or set, no intent, no barrier key, and no stop that
// only `hold abort` could end. The control is the census as it stood, which set its own hold, wrote
// its intent and put its barrier key before both checks, and left the row held.
func TestHoldACensusThatCannotRunSetsNoHold(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }
	before := h.row()
	for _, c := range []struct {
		name    string
		readers CensusReaders
		args    []string
		says    string
	}{
		{"no reader at all, as this build passes", CensusReaders{}, nil, ErrNoRecordReader.Error()},
		{"no reader of the fresh names", CensusReaders{Recorded: stub, Stores: noStores}, nil, ErrNoFreshNamesReader.Error()},
		{"no writer of the daemon stores", CensusReaders{Recorded: stub, FreshNames: noFreshNames}, nil, ErrNoStoreWriter.Error()},
		{"a --family no cutover row holds", CensusReaders{Recorded: stub, FreshNames: noFreshNames, Stores: noStores},
			[]string{"--family", "session"}, "session is a --family with no cutover row"},
	} {
		code, _, stderr := h.streamsRunReaders(c.readers, append([]string{"census"}, c.args...)...)
		require.Equal(t, 2, code, "%s: the census", c.name)
		require.Contains(t, stderr, c.says, c.name)
		require.Equal(t, before, h.row(), "%s: the census moved the hold row", c.name)
	}
}
