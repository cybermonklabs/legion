//go:build odatrace

package intake

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsinprocess"
)

type readerCloseRig struct {
	server  *testnats.InProcessServer
	hooks   *testnatsinprocess.Hooks
	pool    *pgxpool.Pool
	d       *durableNames
	github  jetstream.ConsumerConfig
	logical string
	clock   *clocktest.Fake
}

func newReaderCloseRig(t *testing.T) readerCloseRig {
	t.Helper()
	server, url := testnats.StartInProcess(t)
	hooks := testnatsinprocess.Hook(t)
	js := inProcessJetStream(t, url)
	identifiedStream(t, js)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	spec := freshSpec(t, &lockedBuffer{}, js)
	clock := clocktest.New(time.Now())
	spec.Clock = clock
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	t.Cleanup(d.close)
	github := githubConsumerConfig(spec, spec.Repositories)
	return readerCloseRig{server: server, hooks: hooks, pool: pool, d: d, github: github, logical: github.Durable, clock: clock}
}

func (r readerCloseRig) requireOpenConnection(t *testing.T, candidate, after string) {
	t.Helper()
	r.d.mu.Lock()
	held, ok := r.d.generations[candidate]
	r.d.mu.Unlock()
	if !ok || held.Conn().IsClosed() {
		t.Fatalf("after %s the daemon holds %s's connection = %t, closed = %t; want it held and open, since a repositories change still reads on it", after, candidate, ok, ok && held.Conn().IsClosed())
	}
}

func (r readerCloseRig) requireSettled(t *testing.T, err error, abandoned string) {
	t.Helper()
	if err != nil {
		t.Fatalf("the repositories change's open of %s = %v, want it settled on a fresh name", r.logical, err)
	}
	rec := selectionOf(t, r.pool, r.logical)
	if rec.Current == abandoned || !isFresh(r.logical, rec.Current) || !slices.Contains(rec.Retired, abandoned) {
		t.Fatalf("the record of %s is %+v, want a fresh current other than %s, which is retired", r.logical, rec, abandoned)
	}
}

//nolint:paralleltest // it installs the server's forced-order hook (testnatsinprocess.Hook, through newReaderCloseRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds a consumer info at that hook's hold point (Hooks.Hold at APIWorker).
func TestForcedOrderARepositoriesChangeOutlivesAReaderThatAbandonsItsCandidate(t *testing.T) {
	r := newReaderCloseRig(t)
	abandoned := consumernames.FreshName(r.logical)
	putRecord(t, r.pool, r.logical, consumernames.Record{Op: &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another boot", Candidate: abandoned, Native: consumernames.NativeNew, ReservedAt: time.Now().Add(-time.Hour)}})
	held := r.hooks.Hold(testnatsinprocess.APIWorker, testnatsinprocess.OnServer(r.server),
		testnatsinprocess.Subject("$JS.API.CONSUMER.INFO."+notificationStream+"."+abandoned))
	opened := make(chan error, 1)
	go func() {
		_, err := r.d.open(context.Background(), r.github, false)
		opened <- err
	}()
	held.Reached(t)
	if _, err := r.d.info(context.Background(), r.logical); err == nil {
		t.Fatalf("the reader's info of %s, whose record selects no consumer, answered", r.logical)
	}
	if retired := selectionOf(t, r.pool, r.logical).Retired; !slices.Contains(retired, abandoned) {
		t.Fatalf("the reader retired %v, want %s among them: the row abandoned nothing", retired, abandoned)
	}
	r.requireOpenConnection(t, abandoned, "the reader's abandon")
	held.Release()
	r.requireSettled(t, testwait.Receive(t, "the repositories change's open to end", opened), abandoned)
}

//nolint:paralleltest // it installs the server's forced-order hook (testnatsinprocess.Hook, through newReaderCloseRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds a create at that hook's hold point (Hooks.Hold at APIWorker).
func TestForcedOrderARepositoriesChangeOutlivesTwoReadersAfterItsCreateOutlivesTheSettleAge(t *testing.T) {
	r := newReaderCloseRig(t)
	createPrefix := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + r.logical + "~"
	held := r.hooks.Hold(testnatsinprocess.APIWorker, testnatsinprocess.OnServer(r.server),
		testnatsinprocess.Where("the create of a fresh name of "+r.logical, func(e testnatsinprocess.Event) bool { return strings.HasPrefix(e.Subject, createPrefix) }))
	opened := make(chan error, 1)
	go func() {
		_, err := r.d.open(context.Background(), r.github, false)
		opened <- err
	}()
	parked := held.Reached(t)
	candidate := strings.Split(strings.TrimPrefix(parked.Subject, "$JS.API.CONSUMER.CREATE."+notificationStream+"."), ".")[0]
	r.clock.Advance(2500 * time.Millisecond)
	if _, err := r.d.info(context.Background(), r.logical); err == nil {
		t.Fatalf("the first reader's info of %s, whose record selects no consumer, answered", r.logical)
	}
	if retired := selectionOf(t, r.pool, r.logical).Retired; !slices.Contains(retired, candidate) {
		t.Fatalf("the first reader retired %v, want the change's candidate %s among them: the row abandoned nothing", retired, candidate)
	}
	r.requireOpenConnection(t, candidate, "the first reader's abandon")
	if _, err := r.d.info(context.Background(), r.logical); err == nil {
		t.Fatalf("the second reader's info of %s, whose record selects no consumer, answered", r.logical)
	}
	r.requireOpenConnection(t, candidate, "the second reader")
	held.Release()
	r.requireSettled(t, testwait.Receive(t, "the repositories change's open to end", opened), candidate)
}
