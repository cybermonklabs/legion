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

const (
	readKeyPrefix   = "read"
	readRequestKeys = readKeyPrefix + ".*.*.*.*"

	readAskMax   = 6 * time.Hour
	readAskRetry = time.Minute
)

func readKey(owner, repo, number, sha string) string {
	return readKeyPrefix + "." + Key(owner, repo, number, sha)
}

func isRequestKey(key string) bool {
	if strings.Count(key, ".") != 4 {
		return false
	}
	return strings.HasPrefix(key, verifyKeyPrefix+".") || strings.HasPrefix(key, readKeyPrefix+".")
}

func readAskAfter(asks int) time.Duration {
	wait := heldAfter
	for i := 0; i < asks && wait < readAskMax; i++ {
		wait *= 2
	}
	return min(wait, readAskMax)
}

type readRequest struct {
	Kind   string `json:"kind"`
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	SHA    string `json:"sha"`
}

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

type readAsk struct {
	snapshot [sha256.Size]byte
	asks     int
	nextAt   int64
}

type owedRead struct {
	key  string
	head contracts.CIHead
	asks int
}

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
