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

func (w *Writer) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	requests, err := w.requests.reads.list(ctx, w.store.kv())
	if err != nil {
		return nil, err
	}
	for _, request := range w.requests.reads.answeredToDelete() {
		if err := w.DoneReading(ctx, request); err != nil {
			w.store.logger.Warn("checks answered read request not deleted",
				slog.String("sha", request.Head.SHA), slog.String("number", request.Head.Number), slog.String("error", err.Error()))
			break
		}
	}
	return requests, nil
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
		w.requests.reads.keepAnswered(key, request)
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
	_, err = kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(request.Revision))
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
	first := now
	switch {
	case r.waiting:
	case r.rerun && now < r.LastEventAt+rerunAskFor.Milliseconds():
		first = r.LastEventAt + z.debounce.Milliseconds()
	default:
		delete(z.reads, key)
		return
	}
	ask, held := z.reads[key]
	if !held || ask.snapshot != r.snapshot {
		ask = readAsk{snapshot: r.snapshot, nextAt: first}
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
