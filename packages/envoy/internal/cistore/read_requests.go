package cistore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	rerunAskFor  = 6 * time.Hour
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

func (s *Store) requestRead(ctx context.Context, head contracts.CIHead, last uint64) (revision uint64, pending bool, err error) {
	buf, err := json.Marshal(readRequest{Kind: readKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA})
	if err != nil {
		return 0, false, err
	}
	rewatched, kv := s.currentHandle()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	write := func(last uint64) (uint64, error) {
		if last != 0 {
			return kvCall(ctx, s.logger, rewatched, func() (uint64, error) { return kv.UpdateWithin(ctx, key, buf, last) })
		}
		revision, err := kvCall(ctx, s.logger, rewatched, func() (uint64, error) { return kv.CreateWithin(ctx, key, buf) })
		return revision, kv.ExpectedEmptyRefusal(key, err)
	}
	revision, err = write(last)
	if !bus.IsCASConflict(err) {
		return revision, err == nil && last != 0, err
	}
	held, err := kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
	switch {
	case err == nil:
		last = held.Revision()
	case errors.Is(err, nats.ErrKeyNotFound):
		last = 0
	default:
		return 0, false, err
	}
	revision, err = write(last)
	return revision, err == nil && last != 0, err
}

func (s *Store) dropReadRequest(ctx context.Context, key string, revision uint64) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	if err := s.deleteReadRequest(ctx, readKeyPrefix+"."+key, revision); err != nil {
		s.logger.Warn("checks read request not deleted", slog.String("key", key), slog.Uint64("request", revision), slog.String("error", err.Error()))
	}
}

func (s *Store) deleteReadRequest(ctx context.Context, key string, revision uint64) error {
	rewatched, kv := s.currentHandle()
	_, err := kvCall(ctx, s.logger, rewatched, func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	})
	if bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	return err
}

func (w *Writer) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return w.requests.reads.list(ctx, w.store.kv())
}

func (w *Writer) DoneReading(ctx context.Context, request contracts.CIReadRequest) error {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	head := request.Head
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	entry, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (nats.KeyValueEntry, error) {
		return kv.GetFromLeader(ctx, key)
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var held readRequest
	want := readRequest{Kind: readKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA}
	if entry.Key() != key || entry.Revision() != request.Revision || !entry.Created().Equal(request.Created) ||
		json.Unmarshal(entry.Value(), &held) != nil || held != want {
		return nil
	}
	return w.store.deleteReadRequest(ctx, key, request.Revision)
}

// RequestReader lists the listener's read requests for a process that writes nothing to their bucket.
type RequestReader struct {
	bucket *ClientReader
	watch  *ReadWatch
}

// NewRequestReader makes a process's one reader of the read requests over client. Its first listing
// starts its watch, and End ends it.
func NewRequestReader(client *bus.Client, logger *logging.Logger, opts ...ReaderOption) *RequestReader {
	return &RequestReader{bucket: NewClientReader(client, opts...), watch: NewReadWatch(logger)}
}

// Requests lists the pending read requests, the one written first ahead.
func (r *RequestReader) Requests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	reader, err := r.bucket.bind()
	if err != nil {
		return nil, err
	}
	ctx, cancel := reader.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return r.watch.list(ctx, reader.bucket)
}

// Wake is signalled for each request that the watch brings, so not before the first listing. It has a buffer
// of one, and one reader.
func (r *RequestReader) Wake() <-chan struct{} {
	return r.watch.wake
}

// End ends the watch within ctx; later listings report its end.
func (r *RequestReader) End(ctx context.Context) {
	r.watch.End(ctx)
}

type readAsk struct {
	snapshot [sha256.Size]byte
	asks     int
	nextAt   int64
	request  uint64
}

type owedRead struct {
	key  string
	head contracts.CIHead
	asks int
}

type forgottenRead struct {
	key     string
	request uint64
}

func (z *summarizer) forgetReadLocked(key string) {
	if request := z.reads[key].request; request != 0 {
		z.forgottenReads = append(z.forgottenReads, forgottenRead{key: key, request: request})
	}
	delete(z.reads, key)
}

func (z *summarizer) dropForgottenReads(ctx context.Context) {
	z.mu.Lock()
	forgotten := z.forgottenReads
	z.forgottenReads = nil
	z.mu.Unlock()
	for _, read := range forgotten {
		z.store.dropReadRequest(ctx, read.key, read.request)
	}
}

func (z *summarizer) oweReadLocked(key string, r cachedRecord, now int64) {
	first := now
	switch {
	case r.rerun && now < r.LastEventAt+rerunAskFor.Milliseconds():
		first = r.LastEventAt + z.debounce.Milliseconds()
	case r.waiting || r.owesCensus || r.owesMembership:
	default:
		z.forgetReadLocked(key)
		return
	}
	ask, held := z.reads[key]
	if !held || ask.snapshot != r.snapshot {
		ask = readAsk{snapshot: r.snapshot, nextAt: first, request: ask.request}
	}
	if now >= ask.nextAt {
		ask.asks++
		ask.nextAt = now + readAskAfter(ask.asks).Milliseconds()
		z.owedReads = append(z.owedReads, owedRead{key: key, head: r.CIHead, asks: ask.asks})
	}
	z.reads[key] = ask
	at := ask.nextAt
	if line := heldLineAt(r); now < line {
		at = min(at, line)
	}
	z.queue.set(key, at)
}

func (z *summarizer) askOwedReads(ctx context.Context, logger *logging.Logger, now int64) {
	z.mu.Lock()
	owed := z.owedReads
	z.owedReads = nil
	z.mu.Unlock()
	for _, read := range owed {
		z.mu.Lock()
		ask, held := z.reads[read.key]
		z.mu.Unlock()
		if !held {
			continue
		}
		write, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
		request, pending, err := z.store.requestRead(write, read.head, ask.request)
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
		ask.request = request
		z.mu.Lock()
		z.reads[read.key] = ask
		z.mu.Unlock()
		logger.Info("checks asked Dispatch to read a held head from GitHub",
			append(fields, slog.Bool("pending", pending), slog.String("next_ask_in", readAskAfter(read.asks).String()))...)
	}
}
