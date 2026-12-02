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

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/testnatsinprocess"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// privateRetryRig is a fresh daemon's consumers on the hooked in-process server, booted on a
// stream that holds the private filters, with its private wake consumer as the consumer a row
// tries again (retryPrivate, openPrivate) and that consumer's record as the row plants it.
type privateRetryRig struct {
	server  *testnats.InProcessServer
	hooks   *testnatsinprocess.Hooks
	pool    *pgxpool.Pool
	logs    *lockedBuffer
	c       *Consumers
	d       *durableNames
	private *tableConsumer
}

func newPrivateRetryRig(t *testing.T) privateRetryRig {
	t.Helper()
	server, url := testnats.StartInProcess(t)
	hooks := testnatsinprocess.Hook(t)
	js := inProcessJetStream(t, url)
	identifiedStream(t, js)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	logs := &lockedBuffer{}
	spec := freshSpec(t, logs, js)
	spec.PrivateRetry = 50 * time.Millisecond
	c, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	t.Cleanup(c.Close)
	return privateRetryRig{server: server, hooks: hooks, pool: pool, logs: logs, c: c, d: c.names.(*durableNames),
		private: tableConsumerOf(t, c, tableRow(spec.Project, "private-wake").Name)}
}

// retry runs Run's retry of the private consumer (retryPrivate) and answers the handle it ends
// with: the handle of the try that went through, or nil once the row's minute is out.
func (r privateRetryRig) retry(t *testing.T) <-chan jetstream.Consumer {
	t.Helper()
	retrying, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	retried := make(chan jetstream.Consumer, 1)
	go func() { retried <- r.c.retryPrivate(retrying, r.private) }()
	return retried
}

// requireOpenConnection fails t unless the daemon still holds candidate's connection, open: a
// reader's close must not land while an open of the same logical name may still read on it.
func (r privateRetryRig) requireOpenConnection(t *testing.T, candidate, after string) {
	t.Helper()
	r.d.mu.Lock()
	held, ok := r.d.generations[candidate]
	r.d.mu.Unlock()
	if !ok || held.Conn().IsClosed() {
		t.Fatalf("after %s the daemon holds %s's connection = %t, closed = %t; want it held and open, since the private consumer's retry still reads on it", after, candidate, ok, ok && held.Conn().IsClosed())
	}
}

// requireSettled fails t unless the retry ended with a handle, at its first try, on a fresh name
// other than abandoned, which the record retired.
func (r privateRetryRig) requireSettled(t *testing.T, handle jetstream.Consumer, abandoned string) {
	t.Helper()
	logical := r.private.Name
	if handle == nil {
		t.Fatalf("the retry of %s ended with no consumer, want it settled on a fresh name:\n%s", logical, r.logs)
	}
	if strings.Contains(r.logs.String(), "a private consumer was not opened") {
		t.Fatalf("a try of %s did not go through, want the first one settled:\n%s", logical, r.logs)
	}
	rec := selectionOf(t, r.pool, logical)
	if rec.Current == abandoned || !isFresh(logical, rec.Current) || !slices.Contains(rec.Retired, abandoned) {
		t.Fatalf("the record of %s is %+v, want a fresh current other than %s, which is retired", logical, rec, abandoned)
	}
}

// One reader under a private consumer's retry: the record of the private wake durable holds a
// create another boot left open, and Run's retry of the consumer (retryPrivate, openPrivate) reads
// its candidate on the candidate's connection, held at the server. A reader beside it
// (Consumers.consumerInfo, as the position, Lag and the failure sweep read) reads the same
// candidate on the same connection, finds it gone, abandons the create and retires the candidate,
// and must not close that connection: the retry's read is still in flight on it, and a close would
// end it on "nats: connection closed", which Ensure does not retry, so the try would not go
// through. Once the hold is released, the retry's read finds the candidate gone, its abandon
// conflicts with the reader's, and Ensure settles on a fresh name at that first try. The control,
// a reader that closes the connection of the candidate it retired while the retry's read is in
// flight on it, ends that read on "nats: connection closed", and the try does not go through.
func TestForcedOrderAPrivateRetryOutlivesAReaderThatAbandonsItsCandidate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnatsinprocess.Hook, through
	// newPrivateRetryRig), a process-wide CompareAndSwap that refuses a second test hooking the
	// server at once, and holds a consumer info at that hook's hold point (Hooks.Hold at APIWorker).
	r := newPrivateRetryRig(t)
	logical := r.private.Name
	abandoned := consumernames.FreshName(logical)
	putRecord(t, r.pool, logical, consumernames.Record{Op: &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another boot", Candidate: abandoned, Native: consumernames.NativeAll, ReservedAt: time.Now().Add(-time.Hour)}})
	held := r.hooks.Hold(testnatsinprocess.APIWorker, testnatsinprocess.OnServer(r.server),
		testnatsinprocess.Subject("$JS.API.CONSUMER.INFO."+notificationStream+"."+abandoned))
	retried := r.retry(t)
	held.Reached(t)
	if _, err := r.c.consumerInfo(context.Background(), logical); err == nil {
		t.Fatalf("the reader's info of %s, whose record selects no consumer, answered", logical)
	}
	if retired := selectionOf(t, r.pool, logical).Retired; !slices.Contains(retired, abandoned) {
		t.Fatalf("the reader retired %v, want %s among them: the row abandoned nothing", retired, abandoned)
	}
	r.requireOpenConnection(t, abandoned, "the reader's abandon")
	held.Release()
	r.requireSettled(t, <-retried, abandoned)
}

// Two readers under a private consumer's retry and its own create: the private wake durable's
// record is gone, as a private consumer none of whose creates went through leaves it, and the
// create of Run's retry (retryPrivate, openPrivate) is held at the server past the settle age
// (2 s). A first reader finds the candidate gone, abandons the create and retires the candidate,
// and a second reads the record after it. Neither may close the candidate's connection while the
// retry's create, and launch's read of the candidate after it, may still be in flight on it: a
// close would end the create, launch would read the candidate again on a new connection, and the
// second reader would close that one under the read, so launch would end on "nats: connection
// closed" rather than retry. Once the hold is released, the retry's publish conflicts with the
// abandon's write, and Ensure settles on a fresh name at that first try, within its
// privateCreateBound. The control, a first reader that closes the connection of the candidate it
// retired while the retry's create is in flight on it, ends launch on "nats: connection closed".
func TestForcedOrderAPrivateRetryOutlivesTwoReadersAfterItsCreateOutlivesTheSettleAge(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnatsinprocess.Hook, through
	// newPrivateRetryRig), a process-wide CompareAndSwap that refuses a second test hooking the
	// server at once, and holds a create at that hook's hold point (Hooks.Hold at APIWorker).
	r := newPrivateRetryRig(t)
	logical := r.private.Name
	if _, err := r.pool.Exec(context.Background(), `delete from intake_consumers where logical = $1`, consumernames.PGKey(rigFamily(), logical)); err != nil {
		t.Fatalf("delete the record of %s: %v", logical, err)
	}
	createPrefix := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + logical + "~"
	held := r.hooks.Hold(testnatsinprocess.APIWorker, testnatsinprocess.OnServer(r.server),
		testnatsinprocess.Where("the create of a fresh name of "+logical, func(e testnatsinprocess.Event) bool { return strings.HasPrefix(e.Subject, createPrefix) }))
	retried := r.retry(t)
	parked := held.Reached(t)
	candidate := strings.Split(strings.TrimPrefix(parked.Subject, "$JS.API.CONSUMER.CREATE."+notificationStream+"."), ".")[0]
	time.Sleep(2500 * time.Millisecond)
	if _, err := r.c.consumerInfo(context.Background(), logical); err == nil {
		t.Fatalf("the first reader's info of %s, whose record selects no consumer, answered", logical)
	}
	if retired := selectionOf(t, r.pool, logical).Retired; !slices.Contains(retired, candidate) {
		t.Fatalf("the first reader retired %v, want the retry's candidate %s among them: the row abandoned nothing", retired, candidate)
	}
	r.requireOpenConnection(t, candidate, "the first reader's abandon")
	if _, err := r.c.consumerInfo(context.Background(), logical); err == nil {
		t.Fatalf("the second reader's info of %s, whose record selects no consumer, answered", logical)
	}
	r.requireOpenConnection(t, candidate, "the second reader")
	held.Release()
	r.requireSettled(t, <-retried, candidate)
}
