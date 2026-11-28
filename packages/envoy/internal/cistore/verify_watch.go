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
// (OpenWriter, Writer.VerifyRequests). A listing that made a watch of its own, as each listing did
// before, walked the bucket's stream from its oldest verify key to its end on the server that
// held the watch's consumer: the bucket keeps one message per key, so a watch of each key's last
// message starts at the stream's first sequence, and every answered request leaves a delete marker
// for the bucket's TTL. A watch that follows the bucket walks it once, when it is made, and then
// reads only what the bucket takes.
//
// The watch is a kvwatch.Watcher of the verify keys alone (kvwatch.WithKeys), which the first
// listing makes and which follows every put and every delete the bucket takes. nats.go's ordered
// consumer carries it across a reconnect, and across a missed idle heartbeat, from the record after
// the last one it delivered, with no new walk, so nothing makes it again for either. It is made
// again only where it cannot go on: the watcher finds a bucket deleted and created again by itself
// and reads the new one (kvwatch's stream probe), and a listing that finds the watcher ended -- its
// connection closed, or its bucket gone -- makes it again on the writer's connection, once a
// listing at most, which the verify loop makes every five seconds (list).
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
}

// errVerifyWatchEnded is a listing's refusal once the process has ended its watch (End).
var errVerifyWatchEnded = errors.New("cistore: the watch of the verify requests has ended")

// errVerifyWatchBehind is a listing's refusal while the watch does not follow its bucket: a read of
// it is under way again, after a bucket deleted and created again.
var errVerifyWatchBehind = errors.New("cistore: the watch of the verify requests is reading them again, and does not follow the bucket yet")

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
// the first listing makes the watcher on it, and a listing that finds the watcher ended, or its copy
// in need of a read that nothing has begun, makes it again on kv's connection. A listing waits for
// the watcher's first read of the requests, and answers an error while the copy does not follow its
// bucket.
func (v *VerifyWatch) list(ctx context.Context, kv bus.KeyValue) ([]contracts.CIVerifyRequest, error) {
	watcher, err := v.watcherOn(kv)
	if err != nil {
		return nil, err
	}
	if watcher.Err() != nil || watcher.NeedsRead() {
		if err := watcher.Rewatch(ctx, kv.Conn()); err != nil {
			return nil, fmt.Errorf("cistore: the watch of the verify requests ended, and making it again failed: %w", err)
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
	stream := v.stream.UnixNano()
	requests := make([]contracts.CIVerifyRequest, 0, v.requests.Len())
	for _, request := range v.requests.All() {
		request.Stream = stream
		requests = append(requests, request)
	}
	slices.SortFunc(requests, func(a, b contracts.CIVerifyRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return requests, nil
}

// watcherOn is the watch's watcher, which it makes on kv and starts when no listing has made one
// yet.
func (v *VerifyWatch) watcherOn(kv bus.KeyValue) (*kvwatch.Watcher, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return nil, errVerifyWatchEnded
	}
	if v.watcher == nil {
		v.watcher = kvwatch.New("ci verify requests", kv, verifyCache{v}, kvwatch.WithKeys(verifyRequestKeys), kvwatch.WithLogger(v.logger.Slog()))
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

// BeginRead starts a read of the verify keys (kvwatch.Copy.BeginRead). Every request stays.
func (c verifyCache) BeginRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.BeginRead(read)
}

// Apply takes one record of a verify key (kvwatch.Copy.Delivered). The copy makes no write of its
// own (kvwatch.Copy.Put, Apply, Evict), so its revision fence guards nothing, and a key it keeps no
// request for -- a delete or purge marker, a value that names another head -- is forgotten whole
// (kvwatch.Copy.Forget): every answered request leaves a marker, and the fence would otherwise hold
// one entry for each until a read of the whole set swept it, which a watch made once never makes.
func (c verifyCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	_ = c.v.requests.Delivered(entry) // decodeVerifyRequest answers no error
	if _, kept := c.v.requests.Get(entry.Key); !kept {
		c.v.requests.Forget(entry.Key)
	}
}

// CompleteRead removes every request the read found no evidence of, and takes the read's stream as
// the one every request the copy now holds was read in.
func (c verifyCache) CompleteRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.CompleteRead()
	c.v.stream = read.Stream
}
