package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

// VerifyWatch is the one watch of the verify requests (verifyRequestKeys) that a process answering
// them keeps for its life: Dispatch's CI reconcile, whose every Writer lists the requests from it
// (OpenWriter, Writer.VerifyRequests). The bucket keeps one message per key, so a new watch of each
// key's last message starts at the stream's first sequence, and every answered request leaves a
// delete marker for the bucket's TTL: the server serves each new watch by walking the stream from
// its oldest verify message to its end, on the server that holds the watch's consumer.
//
// The watch is a kvwatch.Watcher of the verify keys alone (kvwatch.WithKeys), which the first
// listing makes and which follows every put and every delete the bucket takes. These six events
// walk the bucket whole again, each a new watch from the oldest verify message:
//   - the bucket deleted and created again, which the watcher's stream probe finds;
//   - the watcher ended: its connection closed, or nats.go met a failure it does not retry while it
//     made its ordered consumer again. A closed connection is found by the watcher's subscription
//     ending, by a re-read that meets it, or by a listing whose writer is on another connection
//     than the watcher (list): while a re-read waits, the watcher has no subscription to end;
//   - a read whose scan delivers nothing for verifyScanIdle (8 s);
//   - a read whose completion check cannot read the bucket's stream;
//   - reads of the stream failing without a break for longer than the stale bound
//     (verifyStaleBound), after which the copy stops following until a read completes;
//   - a read of the stream answered "stream not found" for the stream the watch reads, which leaves
//     the copy not following until a listing makes the watcher again.
//
// The four the watcher handles itself -- the recreated bucket, the idle scan, the failed completion
// check and the stale bound -- are re-reads, each waiting verifyRereads: 5 s, doubled at each
// re-read up to 2 minutes, and from 5 s again once a read completes. While a re-read waits, the
// watch keeps no consumer: the watcher stops the read it is to re-read when it arms the re-read,
// which deletes that read's consumer, so nats.go does not make it again in the wait, and a read
// whose scan stalls is stopped before nats.go's first check of it (verifyScanIdle). The ended
// watcher and the "stream not found" probe are made again by a listing (list), on the writer's
// connection, by a backoff of its own with the same waits: the first attempt at once, each later
// one 5 s, then 10 s, doubled up to 2 minutes, after the one before, and the next at once again once
// a listing has found the copy following. So a hub that stalls costs each process at most one walk
// of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 s again
// after each read that completes.
//
// Anything else nats.go rides out without a new watch: after a reconnect, and at each check of the
// consumer's idle heartbeats, every 10 s, that finds nothing heard from it since the check before,
// its ordered consumer is made again starting at the record after the last verify record it
// delivered. The server walks the stream from there, every block written since that record, which
// is little while requests arrive every few seconds and more after a quiet spell. A watch that has
// delivered no record yet starts at the stream's first sequence, a walk of the bucket whole, which a
// reconnect or a missed heartbeat check costs.
//
// End ends it at the process's shutdown.
type VerifyWatch struct {
	logger *logging.Logger

	mu sync.Mutex
	// watcher feeds requests, and is nil until the first listing makes it (watcherOn). ended says
	// End has run, after which no listing makes one.
	watcher *kvwatch.Watcher
	ended   bool
	// requests is the copy of the verify keys: each request the bucket holds, at the revision it
	// holds it at (decodeVerifyRequest). stream is the identity of the stream the last read that
	// completed read, which every request a listing answers carries: a listing answers only while
	// the copy follows its bucket, and the copy then holds that stream's requests alone, since the
	// read swept every request it did not deliver.
	requests kvwatch.Copy[contracts.CIVerifyRequest]
	stream   time.Time
	repairs  int
	repairAt time.Time
	// now is the clock repair times its attempts by, time.Now when nil: a test moves its own.
	now func() time.Time
	// options are kvwatch options a test adds after the watch's own, so its watcher's waits run on
	// the test's clock (kvwatch.WithAfterFunc, kvwatch.WithNow): none in production.
	options []kvwatch.Option
}

var verifyRereads = kvwatch.Backoff{First: 5 * time.Second, Max: 2 * time.Minute}

// verifyScanIdle is how long a read's scan may deliver nothing before the read ends as timed out
// (kvwatch.WithScanIdleTimeout), in place of kvwatch's 10 s. The watcher stops a timed-out read
// then, which deletes its consumer (kvwatch.WithRereadBackoff), and that must come before nats.go's
// first check of the consumer's idle heartbeats, 10 s after its create, two 5 s heartbeat intervals
// (nats.go v1.55.0 js.go, orderedHeartbeatsInterval and hbcThresh): a check that heard nothing
// makes the consumer again from the record after the last the read delivered, the stream's first
// sequence when it delivered none, a walk of the bucket whole. 2 s is the margin.
const verifyScanIdle = 8 * time.Second

// verifyStaleBound is how long reads of the bucket's stream may fail without a break before the
// copy stops following and is read whole again (kvwatch.WithStaleBound), in place of kvwatch's 2
// minutes. A walk after the outage would cost more than the resume nats.go makes of its ordered
// consumer, which starts later in the stream, so an outage shorter than this bound costs no walk
// from the stale bound. The cost: while those reads fail, for up to this bound, listings are served
// from a copy nothing can confirm. It can list a request already answered, which costs a GitHub
// read whose MarkVerified changes nothing, and miss one written since its last delivery: that
// request, and every later one the listener writes, is listed only once a delivery brings it. A
// bucket created again in that time is found only once a read answers; meanwhile a request the copy
// lists carries the identity of the stream its last complete read read, and MarkVerified refuses an
// answer of any other stream. An answer whose write lands in a bucket created again after
// MarkVerified read its stream carries the old stream's identity there, which the listener's
// ClaimStillHeld refuses, so no answer authorizes a settlement in a stream it was not read in.
const verifyStaleBound = 30 * time.Minute

var errVerifyWatchEnded = errors.New("cistore: the watch of the verify requests has ended")

var errVerifyWatchBehind = errors.New("cistore: the watch of the verify requests is reading them again, and does not follow the bucket yet")

var errVerifyWatchDown = errors.New("cistore: the watch of the verify requests does not follow the bucket")

// NewVerifyWatch returns the watch of the verify requests a process keeps, which watches nothing
// until a writer bound over it lists them. Its watcher logs through logger.
func NewVerifyWatch(logger *logging.Logger) *VerifyWatch {
	return &VerifyWatch{
		logger:   logger,
		requests: kvwatch.NewCopy(kvwatch.Rows[contracts.CIVerifyRequest]{Decode: decodeVerifyRequest}),
	}
}

// decodeVerifyRequest is the request a verify key's put holds, at the revision the put got. A value
// that does not name the head of its own key asks for no read, and the copy keeps nothing for it.
func decodeVerifyRequest(entry kvwatch.Entry) (contracts.CIVerifyRequest, bool, error) {
	var request verifyRequest
	if err := json.Unmarshal(entry.Value, &request); err != nil ||
		entry.Key != verifyKey(request.Owner, request.Repo, request.Number, request.SHA) {
		return contracts.CIVerifyRequest{}, false, nil
	}
	return contracts.CIVerifyRequest{
		Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
		Revision: entry.Revision,
		Episode:  request.Generation,
	}, true, nil
}

// list answers every request the copy holds, oldest first, each carrying the identity of the stream
// it was read in, within ctx. kv is the writer's handle, on the connection its process holds now:
// the first listing makes the watcher on it, and a listing that finds the watcher ended, its copy
// in need of a read that nothing has begun, or its handle on another connection than kv's makes it
// again on kv's connection (repair). The bus replaces a connection only once nats.go has closed it
// for good, and a watcher whose read it is to re-read was retired has no subscription whose end
// would say so (kvwatch.Watcher.Rewatch, retire). A listing waits for the watcher's first read of
// the requests, and answers an error while the copy does not follow its bucket.
func (v *VerifyWatch) list(ctx context.Context, kv bus.KeyValue) ([]contracts.CIVerifyRequest, error) {
	watcher, err := v.watcherOn(kv)
	if err != nil {
		return nil, err
	}
	if watcher.Err() != nil || watcher.NeedsRead() || watcher.KV().Conn() != kv.Conn() {
		if err := v.repair(ctx, watcher, kv); err != nil {
			return nil, err
		}
	}
	if err := watcher.WaitComplete(ctx); err != nil {
		return nil, fmt.Errorf("cistore: the watch of the verify requests has not delivered them all: %w", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !watcher.Following() {
		return nil, errVerifyWatchBehind
	}
	v.repairs, v.repairAt = 0, time.Time{}
	stream := v.stream.UnixNano()
	requests := make([]contracts.CIVerifyRequest, 0, v.requests.Len())
	for _, request := range v.requests.All() {
		request.Stream = stream
		requests = append(requests, request)
	}
	slices.SortFunc(requests, func(a, b contracts.CIVerifyRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return requests, nil
}

// repair makes watcher again on kv's connection (kvwatch.Watcher.Rewatch), a walk of the bucket
// whole, unless the backoff (verifyRereads) holds it back: the first attempt is made at once, and
// each later one waits 5 s, doubled at each up to 2 minutes, until a listing finds the copy
// following.
func (v *VerifyWatch) repair(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue) error {
	v.mu.Lock()
	now := time.Now()
	if v.now != nil {
		now = v.now()
	}
	if now.Before(v.repairAt) {
		at := v.repairAt
		v.mu.Unlock()
		return fmt.Errorf("%w; it is made again from %s", errVerifyWatchDown, at.UTC().Format(time.RFC3339))
	}
	v.repairAt = now.Add(verifyRereads.Wait(v.repairs))
	v.repairs++
	v.mu.Unlock()
	if err := watcher.Rewatch(ctx, kv.Conn()); err != nil {
		return fmt.Errorf("%w, and making it again failed: %w", errVerifyWatchDown, err)
	}
	return nil
}

func (v *VerifyWatch) watcherOn(kv bus.KeyValue) (*kvwatch.Watcher, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return nil, errVerifyWatchEnded
	}
	if v.watcher == nil {
		options := append([]kvwatch.Option{
			kvwatch.WithKeys(verifyRequestKeys),
			kvwatch.WithRereadBackoff(verifyRereads),
			kvwatch.WithScanIdleTimeout(verifyScanIdle),
			kvwatch.WithStaleBound(verifyStaleBound),
			kvwatch.WithLogger(v.logger.Slog()),
		}, v.options...)
		v.watcher = kvwatch.New("ci verify requests", kv, verifyCache{v}, options...)
		v.watcher.Start()
	}
	return v.watcher, nil
}

// drop takes the request of key out of the copy where the copy holds it at exactly revision:
// DoneVerifying has deleted it there, or found it gone. A request gone with no delete marker -- a
// purge of its key, or its record expired -- brings the watcher no record that would take it out,
// and every listing would answer it again until a read of the whole set. A newer request the copy
// already holds stays; one the watcher has still to deliver comes after this.
func (v *VerifyWatch) drop(key string, revision uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if request, held := v.requests.Get(key); held && request.Revision == revision {
		v.requests.Forget(key)
	}
}

// End ends the watch at the process's shutdown, within ctx, while the connection still carries
// requests: it stops the watcher and deletes the consumer nats.go made for it (kvwatch.Watcher.End),
// and no listing makes one after it. A watch no listing made ends at once.
func (v *VerifyWatch) End(ctx context.Context) {
	v.mu.Lock()
	watcher := v.watcher
	v.ended = true
	v.mu.Unlock()
	if watcher != nil {
		watcher.End(ctx)
	}
}

// verifyCache is the watch as the cache its watcher feeds (kvwatch.Cache). The hooks are its own
// type's, so nothing but the watcher calls them.
type verifyCache struct{ v *VerifyWatch }

func (c verifyCache) BeginRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.BeginRead(read)
}

// Apply takes one record of a verify key (kvwatch.Copy.Delivered). The copy makes no write of its
// own (kvwatch.Copy.Put, Apply, Evict), so its revision fence guards nothing, and a key it keeps no
// request for -- a delete or purge marker, a value that names another head -- is forgotten whole
// (kvwatch.Copy.Forget): every answered request leaves a marker, and the fence would otherwise hold
// one entry for each until a read of the whole set swept it.
func (c verifyCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	_ = c.v.requests.Delivered(entry) // decodeVerifyRequest answers no error
	if _, kept := c.v.requests.Get(entry.Key); !kept {
		c.v.requests.Forget(entry.Key)
	}
}

func (c verifyCache) CompleteRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.CompleteRead()
	c.v.stream = read.Stream
}
