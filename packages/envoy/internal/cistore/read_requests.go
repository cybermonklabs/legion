package cistore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// Read requests: the listener asking Dispatch to read a held head from GitHub.
//
// A head's record waits on a check run's end, or on a suite that holds it, until a webhook says the
// run ended. A delivery GitHub never made, or one the redelivery sweep gave up after GitHub's 72
// hours, leaves the record waiting for ever, and no settlement of the head is ever published. The
// summary loop already names such a record once it has had no event for heldAfter (verdictStuck,
// the held line). A record held that way on a run or a suite that has not finished asks Dispatch,
// through the CI bucket, to read the head from GitHub once: it writes a read request, the key
// readKey of the head. Dispatch's CI verify loop lists the read requests (Writer.ReadRequests),
// reads each head whole, writes what it read into the record by the record's own rules, and deletes
// the request (Writer.DoneReading). A run GitHub finished is then in the record, and the head
// settles as any other.
//
// A read changes nothing where GitHub still runs the run, and the record's snapshot then stays as
// it was. So the loop asks again for the same snapshot only after a wait that doubles at each ask,
// from twice heldAfter to readAskMax (readAskAfter): a head GitHub keeps running for days costs a
// read at 10, 30, 70, 150, 310 and 630 minutes after its last event and then one each readAskMax,
// and a run that ends after a read is read once more within that wait even when its own webhook
// is lost too.
// A new observation moves the snapshot and starts the count again. The waits are this replica's
// memory: a restart asks once more for each held head, and two replicas asking at once write one
// request, since a request is written only where none is pending (requestRead).
//
// A record that holds no check that has not finished and no suite that holds it is held for
// another reason -- it holds no check at all, its checks carry no run id, or it overflowed -- and a
// read of GitHub mends none of those, so the loop asks nothing for it (waitsOnAnEnd). The one
// exception is a record that waits for its repository's aggregate check: that run's own webhook
// may be lost, and a read brings it, so the loop asks for it as for an end (Store.rowOf).
//
// A Dispatch of a release before read requests lists verify requests alone (verifyRequestKeys), so
// it reads none of these and leaves each in the bucket until its TTL; a listener of a release
// before them decodes one as a record stored under another key than its own and keeps none of it
// (DecodeState).
const (
	// readKeyPrefix begins every read request's key: readKeyPrefix, then the head's record key,
	// five tokens as a verify request has (isRequestKey).
	readKeyPrefix = "read"
	// readRequestKeys is the watch filter of every read request and of nothing else.
	readRequestKeys = readKeyPrefix + ".*.*.*.*"

	// readAskMax is the longest the summary loop waits between two read requests of one snapshot
	// of a held head (readAskAfter). Six hours holds a head GitHub keeps running until the
	// bucket's seven-day TTL to about 32 reads in all, and bounds how late a run whose end
	// webhook GitHub never delivered reaches the record once the reads before it found the run
	// still going.
	readAskMax = 6 * time.Hour
	// readAskRetry is how soon the summary loop writes a read request again after a write that
	// failed: the request is the head's only way out of a lost end, so a NATS that did not take
	// one write is asked again within the minute rather than at the next doubled wait.
	readAskRetry = time.Minute
)

// readKey is the key of the read request of one head.
func readKey(owner, repo, number, sha string) string {
	return readKeyPrefix + "." + Key(owner, repo, number, sha)
}

// isRequestKey reports whether key is a request of Dispatch's rather than a record: a verify
// request or a read request, the prefix and the four tokens of a record key. A record's key has
// four tokens, whatever its owner is called, so no record is ever taken for one.
func isRequestKey(key string) bool {
	if strings.Count(key, ".") != 4 {
		return false
	}
	return strings.HasPrefix(key, verifyKeyPrefix+".") || strings.HasPrefix(key, readKeyPrefix+".")
}

// readAskAfter is how long the summary loop waits after the asks-th read request of one snapshot
// before it writes the next: heldAfter doubled asks times, up to readAskMax.
func readAskAfter(asks int) time.Duration {
	wait := heldAfter
	for i := 0; i < asks && wait < readAskMax; i++ {
		wait *= 2
	}
	return min(wait, readAskMax)
}

// readRequest is the value of a read request: the head to read, under the owner and name GitHub
// gives the repository, which is what the record is keyed by. Kind names it, so a value read alone
// says what it is.
type readRequest struct {
	Kind   string `json:"kind"`
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	SHA    string `json:"sha"`
}

// requestRead writes the read request of head where the bucket holds none pending, and answers
// whether it wrote one. It is a create, never a put: a request another replica wrote, or this one
// wrote before Dispatch read it, is the same read, and writing it again would only move its
// revision. The create is sent under ctx (bus.KeyValue.CreateWithin), as every write kvCall leaves
// running when ctx ends is.
func (s *Store) requestRead(ctx context.Context, head contracts.CIHead) (bool, error) {
	buf, err := json.Marshal(readRequest{Kind: readKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA})
	if err != nil {
		return false, err
	}
	kv := s.kv()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.CreateWithin(ctx, key, buf) })
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}

// ReadRequests lists every read request the bucket holds, each with the revision it holds it at,
// which DoneReading deletes it at. It reads them in one watch, within ctx and RecordWait on the
// writer's clock, and a watch that ends before it has delivered every request is an error. A
// value that does not name the head of its own key asks for no read. The watch's stop, once it has
// delivered every request, ends at the loss of its connection (bus.KeyWatcher.Stop), so a listing
// whose consumer delete the loss cut off answers at the loss and not at that delete's 5 s.
func (w *Writer) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	watcher, err := w.store.kv().WatchKeys(ctx, readRequestKeys, jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	var requests []contracts.CIReadRequest
	for entry := range watcher.Updates() {
		if entry == nil {
			_ = watcher.Stop()
			go bus.DrainWatcher(watcher)
			return requests, nil
		}
		var request readRequest
		if err := json.Unmarshal(entry.Value(), &request); err != nil ||
			entry.Key() != readKey(request.Owner, request.Repo, request.Number, request.SHA) {
			continue
		}
		requests = append(requests, contracts.CIReadRequest{
			Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
			Revision: entry.Revision(),
			Created:  entry.Created(),
		})
	}
	return nil, fmt.Errorf("cistore: the watch of the read requests ended before it delivered them all: %w", ctx.Err())
}

// DoneReading deletes head's read request if the bucket still holds it at revision, the one the
// caller read and answered. A request written since is a newer one, which the delete leaves for
// the next read, and a request already gone is no error. The delete is sent under ctx
// (bus.KeyValue.DeleteWithin), within RecordWait on the writer's clock, as DoneVerifying's is and
// for the same reason: Dispatch's verify loop deletes holding its ci-verify lease.
func (w *Writer) DoneReading(ctx context.Context, head contracts.CIHead, revision uint64) error {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	_, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	})
	if err == nil || bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	return err
}

// readAsk is what the summary loop remembers of a held head it asked Dispatch to read: the
// snapshot it asked for, how many requests of that snapshot it has written, and the millisecond
// from which it writes the next.
type readAsk struct {
	snapshot [sha256.Size]byte
	asks     int
	nextAt   int64
}

// owedRead is one read request a pass owes: the key and the head of the record it is owed for.
type owedRead struct {
	key  string
	head contracts.CIHead
	asks int
}

// oweReadLocked owes a read request for r, the row cached under key and filed stuck at now, where
// r waits on an end (waitsOnAnEnd) and the wait since the last request of its snapshot has run out
// (readAskAfter), and queues the key at the millisecond the next request falls due, so a pass
// looks at it again then with nothing changed. The pass writes what is owed once it has let z.mu
// go (askOwedReads). Callers hold z.mu.
func (z *summarizer) oweReadLocked(key string, r cachedRecord, now int64) {
	if !r.waiting {
		delete(z.reads, key)
		return
	}
	ask, held := z.reads[key]
	if !held || ask.snapshot != r.snapshot {
		ask = readAsk{snapshot: r.snapshot, nextAt: now}
	}
	if now >= ask.nextAt {
		ask.asks++
		ask.nextAt = now + readAskAfter(ask.asks).Milliseconds()
		z.owedReads = append(z.owedReads, owedRead{key: key, head: r.CIHead, asks: ask.asks})
	}
	z.reads[key] = ask
	z.queue.set(key, ask.nextAt)
}

// askOwedReads writes each read request owed (oweReadLocked) and logs it. Each write is sent within
// ctx, the summary loop's, and RecordWait on the store's clock, so the loop's end ends a write in
// flight. A write that fails is written again after readAskRetry, while the record still holds the
// snapshot it was owed for.
func (z *summarizer) askOwedReads(ctx context.Context, logger *logging.Logger, now int64) {
	z.mu.Lock()
	owed := z.owedReads
	z.owedReads = nil
	z.mu.Unlock()
	for _, read := range owed {
		write, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
		written, err := z.store.requestRead(write, read.head)
		cancel()
		fields := []slog.Attr{
			slog.String("owner", read.head.Owner),
			slog.String("repo", read.head.Repo),
			slog.String("number", read.head.Number),
			slog.String("sha", read.head.SHA),
			slog.Int("asks", read.asks),
		}
		if err != nil {
			logger.Warn("checks read request not written", append(fields, slog.String("error", err.Error()))...)
			z.mu.Lock()
			if ask, held := z.reads[read.key]; held && ask.asks == read.asks {
				ask.asks--
				ask.nextAt = now + readAskRetry.Milliseconds()
				z.reads[read.key] = ask
				z.queue.set(read.key, ask.nextAt)
			}
			z.mu.Unlock()
			continue
		}
		logger.Info("checks asked Dispatch to read a held head from GitHub",
			append(fields, slog.Bool("pending", !written), slog.String("next_ask_in", readAskAfter(read.asks).String()))...)
	}
}
