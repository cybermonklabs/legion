package writerhold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
)

// raftzReads is a monitoring client's transport that counts the /raftz reads of each declared
// server, by its monitoring address, and refuses them while refuse is set; every other read goes
// through as it is. Before it sends the read plants names, counted from 1 since the last counted,
// it runs that plant, and keeps the plant's error for planted.
type raftzReads struct {
	mu     sync.Mutex
	refuse bool
	read   map[string]int
	reads  int
	plants map[int]func() error
	errs   []error
}

func (r *raftzReads) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/raftz" {
		r.mu.Lock()
		r.read[req.URL.Host]++
		r.reads++
		refuse, plant := r.refuse, r.plants[r.reads]
		r.mu.Unlock()
		if plant != nil {
			if err := plant(); err != nil {
				r.mu.Lock()
				r.errs = append(r.errs, err)
				r.mu.Unlock()
			}
		}
		if refuse {
			return nil, errors.New("this monitoring port answers no /raftz")
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// counted is how many /raftz reads each server's address took since the last counted, and clears
// the count and the plants; refusing sets whether the reads after it are refused, and plants
// what runs before which of them.
func (r *raftzReads) counted(refusing bool, plants map[int]func() error) map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	read := r.read
	r.read, r.reads, r.refuse, r.plants = map[string]int{}, 0, refusing, plants
	return read
}

// planted is the error of each plant that failed.
func (r *raftzReads) planted() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errs)
}

// listConsumerNames is every consumer name of stream on nc, from CONSUMER.NAMES page by page, each
// page asked from the names read so far: the names the meta layer's assignments hold, where
// CONSUMER.LIST reads each consumer's info from its own group. A total that changes between pages,
// a page that adds no name before the total is reached, and a name listed twice are its error.
func listConsumerNames(ctx context.Context, nc *nats.Conn, stream string) ([]string, error) {
	subject := "$JS.API.CONSUMER.NAMES." + stream
	var names []string
	for total := -1; total < 0 || len(names) < total; {
		var page struct {
			Total     int      `json:"total"`
			Consumers []string `json:"consumers"`
		}
		if err := streams.Request(ctx, nc, subject, map[string]int{"offset": len(names)}, &page); err != nil {
			return nil, err
		}
		switch {
		case total >= 0 && page.Total != total:
			return nil, fmt.Errorf("%s answered a total of %d, then %d", subject, total, page.Total)
		case len(page.Consumers) == 0 && len(names) < page.Total:
			return nil, fmt.Errorf("%s answered no name past %d of %d", subject, len(names), page.Total)
		}
		total = page.Total
		for _, name := range page.Consumers {
			if slices.Contains(names, name) {
				return nil, fmt.Errorf("%s listed %s twice", subject, name)
			}
			names = append(names, name)
		}
	}
	return names, nil
}

// consumerNames are stream's consumers, read as the operator.
func (h *heldStack) consumerNames(stream string) []string {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	names, err := listConsumerNames(context.Background(), nc, stream)
	require.NoError(h.t, err, "list %s's consumers", stream)
	return names
}

// The held `streams census` takes its listings inside the hold's meta barrier (MetaBarrier, with
// the hold's id, on the census's own connection): it reads every declared server's
// /raftz?group=_meta_ around them, and while no server answers its meta group the census is
// UNKNOWN and removes nothing, so a consumer planted on the notification stream, which no declared
// shape names, stays. Then, with every /raftz answered, the transport makes an undeclared consumer
// before on the notification stream at the barrier's first /raftz read, before its barrier stream
// and its listing, and another, after, at its first read after the listing: the census removes the
// planted consumer and before, which only a listing inside the barrier sees, and names nothing of
// after, which a listing after the barrier would see. Each declared server's meta group is read
// twice, before the barrier and after the listing, so the two plants stand either side of the one
// listing. Under the hold the stack admits only the operator, whose held grant makes no
// undeclared stream (natsgrant.Operator: STREAM.CREATE of the declared streams and the barrier's
// alone), so this row plants consumers; TestStreamsCensusListsInsideTheMetaBarrier holds the
// streams' listing to the same order. It fails when the census lists the notification stream's
// consumers outside the barrier, before it or after it.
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

	// Consumers no declared shape names, made under the held grant.
	operator, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	defer operator.Close()
	js, err := jetstream.New(operator)
	require.NoError(t, err)
	plant := func(name string) func() error {
		return func() error {
			_, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy})
			return err
		}
	}
	require.NoError(t, plant("plant")())

	raftz := &raftzReads{read: map[string]int{}}
	raftz.counted(true, nil)
	h.op.Hub.HTTP = &http.Client{Transport: raftz}
	waits := h.op.waits
	h.op.waits.barrier = 2 * time.Second
	code, stdout, stderr := h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	h.op.waits = waits
	require.Equal(t, 2, code, "a census whose meta barrier reads no meta group")
	require.Contains(t, stdout+stderr, "/raftz")
	require.Contains(t, stdout+stderr, "answered no one meta term and leader within 2s")
	require.NotContains(t, stdout, "plant", "a census with no meta barrier answered named the planted consumer")
	servers := len(h.s.Cluster.Servers)
	require.NotEmpty(t, raftz.counted(false, map[int]func() error{1: plant("before"), servers + 1: plant("after")}), "the census read no /raftz")
	require.Contains(t, h.consumerNames(bus.Stream), "plant", "a census with no meta barrier answered removed the planted consumer")

	code, stdout, _ = h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	require.Empty(t, raftz.planted(), "the plants")
	read := raftz.counted(false, nil)
	require.Len(t, read, servers, "the census did not read each declared server's /raftz: %v", read)
	for address, reads := range read {
		require.Equal(t, 2, reads, "the census read %s's /raftz %d times, not once before its barrier and once after its listing, so the plants do not stand either side of one listing", address, reads)
	}
	require.Equal(t, 1, code, "the census with every meta group answered")
	require.Contains(t, stdout, "CHANGED "+bus.Stream+" consumer plant: removed")
	require.Contains(t, stdout, "CHANGED "+bus.Stream+" consumer before: removed", "the census missed the consumer made inside its barrier, before its listing")
	require.NotContains(t, stdout, "consumer after", "the census named the consumer made after its barrier's listing")
	names := h.consumerNames(bus.Stream)
	require.NotContains(t, names, "plant", "the census kept the planted consumer")
	require.NotContains(t, names, "before", "the census kept the consumer made inside its barrier")
	require.Contains(t, names, "after", "the census removed the consumer made after its barrier's listing")
}
