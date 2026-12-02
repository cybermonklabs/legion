package writerhold

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
)

// raftzReads is a monitoring client's transport that counts the /raftz reads of each declared
// server, by its monitoring address, and refuses them while refuse is set; every other read goes
// through as it is.
type raftzReads struct {
	mu     sync.Mutex
	refuse bool
	read   map[string]int
}

func (r *raftzReads) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/raftz" {
		r.mu.Lock()
		r.read[req.URL.Host]++
		refuse := r.refuse
		r.mu.Unlock()
		if refuse {
			return nil, errors.New("this monitoring port answers no /raftz")
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// counted is how many /raftz reads each server's address took since the last counted, and clears
// the count; refusing sets whether the reads after it are refused.
func (r *raftzReads) counted(refusing bool) map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	read := r.read
	r.read, r.refuse = map[string]int{}, refusing
	return read
}

// consumerNames are stream's consumers, read as the operator.
func (h *heldStack) consumerNames(stream string) []string {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	names, err := streams.ListConsumerNames(context.Background(), nc, stream)
	require.NoError(h.t, err, "list %s's consumers", stream)
	return names
}

// The held `streams census` takes its listings inside the hold's meta barrier (MetaBarrier, with
// the hold's id, on the census's own connection): it reads every declared server's
// /raftz?group=_meta_ around them, and while no server answers its meta group the census is
// UNKNOWN and removes nothing, so a consumer planted on the notification stream, which no declared
// shape names, stays. The control is the same census with every /raftz answered: it read each
// declared server's meta group, and removed the planted consumer.
func TestHoldTheCensusListsInsideTheMetaBarrier(t *testing.T) {
	t.Parallel()
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }

	// The first census sets its hold and stops at its convert check; the session family's cutover
	// row is then written done under that hold.
	code, _, _ := h.streamsRunWith(stub, noStores, "census")
	require.Equal(t, 1, code, "the census before the family is converted")
	id := h.row().HoldID
	_, err := h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)

	// A consumer no declared shape names, made under the held grant.
	operator, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	js, err := jetstream.New(operator)
	require.NoError(t, err)
	_, err = js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "plant", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	operator.Close()

	raftz := &raftzReads{read: map[string]int{}}
	raftz.counted(true)
	h.op.Hub.HTTP = &http.Client{Transport: raftz}
	code, stdout, stderr := h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	require.Equal(t, 2, code, "a census whose meta barrier reads no meta group")
	require.Contains(t, stdout+stderr, "/raftz")
	require.NotContains(t, stdout, "plant", "a census with no meta barrier answered named the planted consumer")
	require.NotEmpty(t, raftz.counted(false), "the census read no /raftz")
	require.Contains(t, h.consumerNames(bus.Stream), "plant", "a census with no meta barrier answered removed the planted consumer")

	code, stdout, _ = h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	require.Equal(t, 1, code, "control: the census with every meta group answered")
	require.Contains(t, stdout, "CHANGED "+bus.Stream+" consumer plant: removed")
	read := raftz.counted(false)
	require.Len(t, read, len(h.s.Cluster.Servers), "control: the census did not read each declared server's /raftz: %v", read)
	for address, reads := range read {
		require.GreaterOrEqual(t, reads, 2, "control: the census read %s's /raftz once, not before and after its listing", address)
	}
	require.NotContains(t, h.consumerNames(bus.Stream), "plant", "control: the census kept the planted consumer")
}
