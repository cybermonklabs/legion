// Package censusstate is the store of the census bucket (bus.CensusBucket): the stream census's
// committed record (FrontierKey), written whole, and the floor counting's committed checkpoint
// (FloorKey), laid out through internal/kvchunk. Every write is a compare-and-set at the revision
// its writer read, sent under its caller's context (KeyValue.UpdateWithin, revision 0 included),
// a lost answer is read back from the bucket's leader by the commit's nonce, and a refusal answers
// the record the leader holds, so the census and the floor counting fence a holder whose turn has
// passed. Every listener that may run the census watches the bucket with one watcher, whose copy
// feeds an immutable snapshot of the committed records, bound to the bucket incarnation it was
// read from (Snapshot), which a scrape reads with no request (RegisterCensusSeries).
//
// The store is telemetry: no delivery reads it. A listener whose NATS user may not open the bucket
// keeps a store that answers ErrNotOpen and serves nothing, and opens the bucket as soon as an
// attempt of its own succeeds (repairUntilStopped), at once after each connection event (Rewatch),
// as the known-session store does (internal/session).
package censusstate

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// bucketOpenWait bounds the one JetStream request that tells an attempt to open the bucket whether
// this listener may open it, as the known-session store's does: a bucket the listener's NATS user
// may not open is refused by the server dropping the request, which costs the wait in full.
const bucketOpenWait = 2 * time.Second

// bucketServeWait is the wait every bucket call made after the open gets, the 10 seconds every
// other store of the listener gives its bucket calls; a commit's own context bounds it besides.
const bucketServeWait = 10 * time.Second

// repairRetryFirst and repairRetryMax are the waits between the attempts of the store's one
// background repair (repairUntilStopped): the first, then twice the one before it up to the cap,
// until an attempt leaves nothing to repair or the store stops. A connection event makes an
// attempt at once (Rewatch), so a grant applied by a reload that reconnects the listener is taken
// without waiting out the cap.
const (
	repairRetryFirst = time.Second
	repairRetryMax   = 5 * time.Minute
)

// The store's periodic passes (maintain): a look at the watcher every checkInterval, which arms the
// repair for a watcher that ended or whose copy needs a read nothing is making, as the listener's
// self-health monitor does for the caches it watches; the collection of the chunks no record names
// every collectInterval; and the purge of the markers of deleted chunks every kvchunk.MarkerGrace.
const (
	checkInterval   = 30 * time.Second
	collectInterval = time.Hour
)

// storeName names the store's watcher, in its log lines and its terminal error.
const storeName = "census store"

// floorRecordName names the floor checkpoint in the lines internal/kvchunk logs.
const floorRecordName = "census floor checkpoint"

// Option configures a Store.
type Option func(*options)

type options struct {
	replicas  int
	log       *slog.Logger
	openWait  time.Duration
	serveWait time.Duration
	opened    func()
	// now is the store's clock for kvchunk's write bound and grace and for the markers' grace:
	// time.Now unless a test sets another (export_test.go). A baseline's write time is the wall
	// clock's and never this one's (StartBaseline).
	now func() time.Time
	// clock arms the repair's waits and the periodic passes' ticks: the wall clock unless a test
	// sets a fake (export_test.go).
	clock envoyclock.Clock
	// retryFirst and retryMax are the repair's waits, which a test shortens; watchOptions is what a
	// test adds to the watcher's options; chunkBarrierWait bounds the collection's wait for the copy
	// to catch up (kvchunk.CollectionReady), zero for kvchunk.WriteBound.
	retryFirst       time.Duration
	retryMax         time.Duration
	watchOptions     []kvwatch.Option
	chunkBarrierWait time.Duration
}

// WithReplicas sets the copies the bucket is created with, the deployment's replica count
// (bus.ReplicasEnvVar). The program's keeper raises the copies of a bucket found with fewer, once
// WithOpened has registered it there.
func WithReplicas(n int) Option {
	return func(o *options) { o.replicas = n }
}

// WithLogger sets the logger the store and its watcher write through.
func WithLogger(log *slog.Logger) Option {
	return func(o *options) { o.log = log }
}

// WithOpenWait sets the wait of each attempt's one request for the bucket, bucketOpenWait unless a
// test build sets another. A d of zero or less keeps bucketOpenWait.
func WithOpenWait(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.openWait = d
		}
	}
}

// WithServeWait sets the wait of every bucket call after the open, bucketServeWait unless a test
// build sets another. A d of zero or less keeps bucketServeWait.
func WithServeWait(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.serveWait = d
		}
	}
}

// WithOpened sets what the store calls each time an attempt of its own has opened the bucket, the
// first open and each open again of a bucket it found gone: the listener registers the bucket with
// its keeper there (bus.Client.KeepBucket), so the keeper reads the bucket only once its grant has
// let the store open it.
func WithOpened(opened func()) Option {
	return func(o *options) { o.opened = opened }
}

// Store is the census bucket's store (New). Every method is safe on a nil Store, which opens
// nothing, serves nothing and answers each read and write ErrNotOpen.
type Store struct {
	options

	// mu is the one cache lock: it guards records, chunks, markers and the read the watcher has
	// under way (readEpoch, readStream), which the watcher's hooks and the store's write-through,
	// collection and marker pass all take, and published is written under it. Its order is mu,
	// then the watcher's own lock (kvwatch.Cache).
	mu         sync.RWMutex
	records    kvwatch.Copy[row]
	chunks     *kvchunk.Chunks
	markers    *kvchunk.Markers
	readEpoch  uint64
	readStream time.Time
	// published is the snapshot of the copy's records of the read under way's incarnation,
	// replaced whole at every change of the copy (publishLocked). Snapshot reads it with no lock.
	published atomic.Pointer[Snapshot]
	// validFrom is the first watcher epoch the store may serve: a read or a write that found the
	// bucket gone raises it past that bucket's epoch, so nothing of an incarnation found gone is
	// served even before the watcher's own read of the stream finds it gone.
	validFrom atomic.Uint64
	// markerPurgeFailed is set once a marker pass that failed has been logged, and cleared by a
	// pass that purged, so a refusal is logged once until it ends.
	markerPurgeFailed atomic.Bool

	// openMu guards conn, watcher, started, asked, covered and reopen.
	openMu sync.RWMutex
	// conn is the connection the store opens and moves to, the one it was built with until a
	// connection event moves it (Rewatch).
	conn *nats.Conn
	// watcher feeds the copy and holds the handle every read and write goes through, nil until the
	// bucket opens.
	watcher *kvwatch.Watcher
	// started is set by Open: no attempt is made, and no repair armed, before it.
	started bool
	// asked counts the moves the listener asked for, one per connection event (Rewatch), and
	// covered the count the last attempt that succeeded carried out, as the known-session store
	// counts them: nats.go reconnects in place, so the connection alone cannot say a move is owed.
	asked, covered uint64
	// reopen is set when a read or a write found the bucket gone: the next attempt creates the
	// bucket again before it moves the watcher onto it.
	reopen bool

	// repairMu serializes the attempts, a connection event's (Rewatch), a reopen's and the
	// background retry's, and guards repairing and moveFailed. It is a ctxlock.Mutex so a caller
	// with a context waits for it only while that context lasts.
	repairMu   ctxlock.Mutex
	repairing  bool
	moveFailed bool

	// wake makes the retry attempt at once, after a connection event that found no bucket open.
	wake chan struct{}
	// stopped ends the repair and the periodic passes, and keeps an attempt that opens the bucket
	// after it from installing a watcher; stopOnce closes it once.
	stopped  chan struct{}
	stopOnce sync.Once
}

// New is a store of the census bucket on conn that has opened nothing: no request is sent and no
// goroutine runs until Open, so a listener builds it at its start and opens it only once its grant
// is known to carry the bucket. The error is conn's JetStream context's alone, which leaves nothing
// to open anything with.
func New(conn *nats.Conn, options ...Option) (*Store, error) {
	opts := defaultOptions()
	for _, option := range options {
		option(&opts)
	}
	if _, err := bus.JetStreamOn(conn, nats.MaxWait(opts.openWait)); err != nil {
		return nil, err
	}
	s := &Store{
		options: opts,
		chunks:  kvchunk.NewChunks(opts.now),
		markers: kvchunk.NewMarkers(),
		conn:    conn,
		wake:    make(chan struct{}, 1),
		stopped: make(chan struct{}),
	}
	s.records = kvwatch.NewCopy(kvwatch.Rows[row]{Decode: s.decodeLocked})
	return s, nil
}

func defaultOptions() options {
	return options{
		replicas:   1,
		openWait:   bucketOpenWait,
		serveWait:  bucketServeWait,
		now:        time.Now,
		retryFirst: repairRetryFirst,
		retryMax:   repairRetryMax,
	}
}

// Open makes the store's first attempt to open the bucket, within ctx and the open wait, creating
// it where it is absent (file storage, one entry of history, no maximum age, WithReplicas' copies),
// and starts the periodic passes. A bucket that does not open - a NATS user whose grant does not
// carry it - is no error: the store logs one WARN naming it, serves nothing, and goes on
// attempting the bucket in the background until one attempt opens it, at once after each
// connection event (Rewatch). Only the first call does anything, and none after StopWatch. The
// attempt holds repairMu, as every attempt does, so a connection event's attempt made meanwhile
// installs no second watcher.
func (s *Store) Open(ctx context.Context) {
	if s == nil {
		return
	}
	s.openMu.Lock()
	first := !s.started && !s.isStopped()
	s.started = true
	s.openMu.Unlock()
	if !first {
		return
	}
	err := s.repairMu.LockContext(ctx)
	opened := false
	if err == nil {
		var kv bus.KeyValue
		s.openMu.RLock()
		conn := s.conn
		s.openMu.RUnlock()
		if kv, err = openBucket(ctx, conn, s.replicas, s.openWait, s.serveWait); err == nil {
			opened = s.startWatch(kv)
		}
		s.repairMu.Unlock()
	}
	if err != nil {
		s.logger().Warn("the census bucket is not open; this listener's census store reads and writes no record, and serves none, until an attempt of its own opens the bucket",
			slog.String("bucket", bus.CensusBucket), slog.String("error", err.Error()))
		s.armRepair()
	} else if opened {
		s.wasOpened()
	}
	go s.maintain()
}

// openBucket makes one attempt to open the bucket on conn: one request asks for it, waiting
// openWait, and only a bucket the server says it does not hold is created (bus.EnsureKeyValue), so
// a denied attempt costs the wait and nothing more. The handle it answers waits serveWait on each
// call, which the caller's own context bounds besides.
func openBucket(ctx context.Context, conn *nats.Conn, replicas int, openWait, serveWait time.Duration) (bus.KeyValue, error) {
	opening, err := bus.JetStreamOn(conn, nats.MaxWait(openWait))
	if err != nil {
		return bus.KeyValue{}, err
	}
	if _, err := opening.KeyValue(bus.CensusBucket); errors.Is(err, nats.ErrBucketNotFound) {
		if _, err := bus.EnsureKeyValue(ctx, conn, opening, bucketConfig(replicas)); err != nil {
			return bus.KeyValue{}, err
		}
	} else if err != nil {
		return bus.KeyValue{}, err
	}
	serving, err := bus.JetStreamOn(conn, nats.MaxWait(serveWait))
	if err != nil {
		return bus.KeyValue{}, err
	}
	return bus.OpenKeyValue(ctx, conn, serving, bus.CensusBucket)
}

// bucketConfig is the census bucket: file storage, one entry of history, no maximum age, at
// replicas copies.
func bucketConfig(replicas int) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{Bucket: bus.CensusBucket, History: 1, Replicas: replicas, Storage: nats.FileStorage}
}

// startWatch installs the watcher of the bucket kv is a handle on and starts it, and reports
// whether it did: a store already stopped installs nothing, so a bucket that opens during a
// shutdown leaves no watcher behind (StopWatch and EndWatch read the watcher under openMu), and a
// store that has its watcher already keeps it. Callers hold repairMu.
func (s *Store) startWatch(kv bus.KeyValue) bool {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if s.isStopped() || s.watcher != nil {
		return false
	}
	options := append([]kvwatch.Option{kvwatch.WithLogger(s.log), kvwatch.WithRequestWait(s.serveWait)}, s.watchOptions...)
	s.watcher = kvwatch.New(storeName, kv, cache{s}, options...)
	s.watcher.Start()
	return true
}

// wasOpened logs an open of the bucket and calls WithOpened's function.
func (s *Store) wasOpened() {
	s.logger().Info("the census bucket is open; this listener's census store reads and writes it, and serves its records once its watcher has read the bucket",
		slog.String("bucket", bus.CensusBucket))
	if s.opened != nil {
		s.opened()
	}
}

// repairResult is what one attempt to repair the store left behind (attemptRepair).
type repairResult int

const (
	// repairNothing is an attempt that found the store current: it is what ends the retry.
	repairNothing repairResult = iota
	// repairOpened is an attempt that opened a bucket that had never opened.
	repairOpened
	// repairMoved is an attempt that moved the watcher, opening the bucket again where it was
	// gone.
	repairMoved
)

// repairUntilStopped is the store's one background repair, as the known-session store's: it
// attempts the store again, waiting retryFirst and then twice the wait before it up to retryMax,
// until an attempt finds nothing left to repair or the store stops. An attempt that repaired
// something, and a connection event (wake), start the waits over. It is armed only under repairMu
// and only while none runs (armRepair), and only this goroutine retires it, so two never run. It
// logs nothing of an attempt that failed: the first failure is logged where it happened.
func (s *Store) repairUntilStopped() {
	clk := cmp.Or[envoyclock.Clock](s.clock, envoyclock.Real())
	for wait := s.retryFirst; ; {
		timer := clk.NewTimer(wait)
		select {
		case <-s.stopped:
			timer.Stop()
			s.retireRepair()
			return
		case <-s.wake:
			timer.Stop()
			wait = s.retryFirst
		case <-timer.C():
		}
		result, err := s.retryRepair()
		if err != nil {
			wait = min(2*wait, s.retryMax)
			continue
		}
		wait = s.retryFirst
		if result == repairNothing {
			return
		}
	}
}

// retryRepair is the background retry's attempt, which retires the retry in the same hold of
// repairMu when it found nothing left to repair. It runs until the store stops.
func (s *Store) retryRepair() (repairResult, error) {
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	ctx, cancel := s.untilStopped()
	defer cancel()
	result, err := s.attemptRepair(ctx)
	if err == nil && result == repairNothing {
		s.repairing = false
	}
	return result, err
}

// repairOnce is one attempt a caller of its own makes within ctx, its wait for repairMu included.
func (s *Store) repairOnce(ctx context.Context) (repairResult, error) {
	if err := s.repairMu.LockContext(ctx); err != nil {
		return repairNothing, err
	}
	defer s.repairMu.Unlock()
	return s.attemptRepair(ctx)
}

// attemptRepair makes one attempt to make the store current on the connection it holds now: it
// opens the bucket while that has never opened; it creates the bucket again and moves the watcher
// onto it once a read or a write found it gone (reopen); and otherwise it moves the watcher and
// its handle to the connection while a move is owed (covered, asked), the watcher has ended
// (kvwatch.Watcher.Err) or its copy needs a read nothing is making (kvwatch.Watcher.NeedsRead).
// Callers hold repairMu, so no other attempt moves the watcher meanwhile.
func (s *Store) attemptRepair(ctx context.Context) (repairResult, error) {
	s.openMu.RLock()
	conn, watcher, asked, covered, reopen := s.conn, s.watcher, s.asked, s.covered, s.reopen
	s.openMu.RUnlock()
	switch {
	case watcher == nil:
		kv, err := openBucket(ctx, conn, s.replicas, s.openWait, s.serveWait)
		if err != nil {
			return repairNothing, err
		}
		if s.startWatch(kv) {
			s.cover(asked, false)
			s.wasOpened()
		}
		return repairOpened, nil
	case reopen:
		// The bucket was found gone: create it where it still is, then read it whole on conn. The
		// watcher's move reads the new bucket's stream, so its copy starts a new epoch there.
		if _, err := openBucket(ctx, conn, s.replicas, s.openWait, s.serveWait); err != nil {
			return repairNothing, err
		}
		if err := watcher.Rewatch(ctx, conn); err != nil {
			s.moveFailed = true
			return repairNothing, err
		}
		s.cover(asked, true)
		s.moveFailed = false
		s.logger().Info("the census bucket was gone; the census store created it again and serves the new bucket's records alone, none until its watcher has read them",
			slog.String("bucket", bus.CensusBucket))
		if s.opened != nil {
			s.opened()
		}
		return repairMoved, nil
	case covered < asked || watcher.Err() != nil || watcher.NeedsRead():
		if err := watcher.Rewatch(ctx, conn); err != nil {
			s.moveFailed = true
			return repairNothing, err
		}
		s.cover(asked, false)
		if s.moveFailed {
			s.moveFailed = false
			s.logger().Info("the census store's watcher is back on this listener's NATS connection; it serves the bucket's records again once its read of the bucket completes",
				slog.String("bucket", bus.CensusBucket))
		}
		return repairMoved, nil
	default:
		return repairNothing, nil
	}
}

// cover records that the attempt that just succeeded carried out every move asked for up to
// asked, and, with reopened, the open again of a bucket found gone.
func (s *Store) cover(asked uint64, reopened bool) {
	s.openMu.Lock()
	if asked > s.covered {
		s.covered = asked
	}
	if reopened {
		s.reopen = false
	}
	s.openMu.Unlock()
}

// armRepair starts the background repair unless one runs already, the store is not open yet or has
// stopped.
func (s *Store) armRepair() {
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	s.armRepairLocked()
}

// armRepairWithin is armRepair for a caller whose wait for repairMu ends with ctx.
func (s *Store) armRepairWithin(ctx context.Context) {
	if s.repairMu.LockContext(ctx) != nil {
		return
	}
	defer s.repairMu.Unlock()
	s.armRepairLocked()
}

// armRepairLocked is armRepair's step, for a caller holding repairMu.
func (s *Store) armRepairLocked() {
	s.openMu.RLock()
	started := s.started
	s.openMu.RUnlock()
	if s.repairing || !started || s.isStopped() {
		return
	}
	s.repairing = true
	go s.repairUntilStopped()
}

// retireRepair records that no repair runs, for the goroutine that ended at the stop.
func (s *Store) retireRepair() {
	s.repairMu.Lock()
	s.repairing = false
	s.repairMu.Unlock()
}

// untilStopped is a context that ends when the store stops, and its cancel.
func (s *Store) untilStopped() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-s.stopped:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// isStopped reports whether StopWatch or EndWatch has run.
func (s *Store) isStopped() bool {
	select {
	case <-s.stopped:
		return true
	default:
		return false
	}
}

// watch is the store's watcher, nil while the bucket is not open and on a nil store.
func (s *Store) watch() *kvwatch.Watcher {
	if s == nil {
		return nil
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.watcher
}

// handle is the watcher and the handle every read and write goes through, with the epoch of the
// bucket incarnation it is a handle on, read together (kvwatch.Watcher.Handle); ErrNotOpen while
// the bucket is not open.
func (s *Store) handle() (*kvwatch.Watcher, bus.KeyValue, uint64, error) {
	w := s.watch()
	if w == nil {
		return nil, bus.KeyValue{}, 0, ErrNotOpen
	}
	kv, epoch := w.Handle()
	return w, kv, epoch, nil
}

// Opened reports whether the store's bucket is open: an attempt of its own opened it. Its records
// are served once the watcher has read them (Snapshot).
func (s *Store) Opened() bool { return s.watch() != nil }

// logger is the logger WithLogger set, or the default one.
func (s *Store) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

// Rewatch moves the watcher and the handle every read and write goes through to conn, after a
// connection event; the listener calls it from a reconnect hook. A store whose bucket is not open
// keeps conn for the attempts that follow and wakes the retry to attempt at once; one not opened
// yet (Open) keeps conn and attempts nothing. A move that failed is retried in the background, and
// its error is returned for the caller's WARN; a move whose run is over (bus.RunEnded) arms no
// retry, since the next connection event's run moves the store again.
func (s *Store) Rewatch(ctx context.Context, conn *nats.Conn) error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	s.conn = conn
	s.asked++
	watcher, started := s.watcher, s.started
	s.openMu.Unlock()
	if !started {
		return nil
	}
	if watcher == nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
		s.armRepairWithin(ctx)
		return nil
	}
	if _, err := s.repairOnce(ctx); err != nil {
		if !bus.RunEnded(ctx, conn) {
			s.armRepairWithin(ctx)
		}
		return err
	}
	return nil
}

// Disconnected says the connection the watcher reads through was lost (kvwatch.Watcher.Disconnected):
// the copy stops following its bucket, and the store serves nothing until a move reads the bucket
// again (Snapshot). The listener calls it from the bus's disconnect hook.
func (s *Store) Disconnected() {
	if w := s.watch(); w != nil {
		w.Disconnected()
	}
}

// StopWatch retires the watcher, the repair and the periodic passes for a shutdown, before the
// connection's drain; an Open after it does nothing.
func (s *Store) StopWatch() {
	if s == nil {
		return
	}
	s.stop()
	if w := s.watch(); w != nil {
		w.Stop()
	}
}

// EndWatch ends the watcher within ctx while the connection still carries requests
// (kvwatch.Watcher.End), and stops the repair and the periodic passes; the listener adds it as a
// drain hook.
func (s *Store) EndWatch(ctx context.Context) {
	if s == nil {
		return
	}
	s.stop()
	if w := s.watch(); w != nil {
		w.End(ctx)
	}
}

// stop closes stopped once, under openMu, so an attempt that opens the bucket after it installs no
// watcher (startWatch) and an Open after it starts nothing.
func (s *Store) stop() {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.stopOnce.Do(func() { close(s.stopped) })
}

// maintain runs the store's periodic passes until it stops: the look at the watcher, the chunk
// collection and the marker purge (checkInterval, collectInterval, kvchunk.MarkerGrace). Each tick
// arms its successor once its pass finishes, and each bucket call waits no longer than the stop. A
// pass that failed is logged, and the next tries again.
func (s *Store) maintain() {
	clk := cmp.Or[envoyclock.Clock](s.clock, envoyclock.Real())
	check := envoyclock.NewTicker(clk, checkInterval, false)
	defer check.Stop()
	collect := envoyclock.NewTicker(clk, collectInterval, false)
	defer collect.Stop()
	purge := envoyclock.NewTicker(clk, kvchunk.MarkerGrace, false)
	defer purge.Stop()
	ctx, cancel := s.untilStopped()
	defer cancel()
	for {
		select {
		case <-s.stopped:
			return
		case <-check.C():
			check.Took()
			if w := s.watch(); w != nil && (w.Err() != nil || w.NeedsRead()) {
				s.armRepair()
			}
			check.Next()
		case <-collect.C():
			collect.Took()
			if collected, err := s.collectChunks(ctx); err != nil {
				s.logger().Warn("the census store could not collect the chunks no record names",
					slog.Int("chunks_collected", collected), slog.String("error", err.Error()))
			}
			collect.Next()
		case <-purge.C():
			purge.Took()
			_, _ = s.purgeChunkMarkers(ctx)
			purge.Next()
		}
	}
}
