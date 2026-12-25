package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

func (w *Writer) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	at := w.store.clock.Now().UnixMilli()
	_, _, marked, err := w.casHead(ctx, kv, head, func(st *State) (bool, error) {
		if st.VerifyHeldStream == stream && (revision < st.VerifyHeldRev || (revision == st.VerifyHeldRev && at == st.VerifyHeldAt)) {
			return false, nil
		}
		st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream, at
		return true, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err == nil && marked {
		held := time.UnixMilli(at)
		w.requests.learnHold(verifyKey(head.Owner, head.Repo, head.Number, head.SHA), verifyHold{revision: revision, stream: stream, at: held, read: held})
	}
	return marked, err
}

// VerifyPlace is where a verify request stands in the verify loop's queue (Writer.VerifyPlaces).
type VerifyPlace struct {
	// Request is the request the place is of: the request asked about where the process's watch of
	// the verify requests holds it or no longer holds its key, and the one the watch holds at the
	// key, with its revision, episode and stream, where the listener has written the request again.
	Request contracts.CIVerifyRequest
	// Written is when the listener last wrote the request's key, the bucket's time of the entry the
	// process's watch of the verify requests holds there, a later request's where the listener has
	// written the request again, and the zero time where the watch no longer holds the key.
	Written time.Time
	// Held is when Dispatch last held the request's answer on its head's record (MarkHeld): the
	// record's verify_held_at where its verify_held_rev and verify_held_stream are the request's
	// revision and stream, and the zero time where no hold of the request is known or the watch
	// holds another request at the key.
	Held time.Time
}

// At is when the request last waited on a look: its last held answer where one is known, and
// else its write.
func (p VerifyPlace) At() time.Time {
	if !p.Held.IsZero() {
		return p.Held
	}
	return p.Written
}

// VerifyPlaces answers, for each of requests, its place in the verify loop's queue (VerifyPlace).
// The process keeps what each read of a record found of a request's hold, its absence included,
// and what it held itself, for as long as the watch holds the request; a request known at most
// fresh ago is answered with no read, so a later pass reads only the records of the requests that
// are new or whose knowledge is older. A request the watch holds at another revision or stream is
// placed as that request, by its write, with no read. The other records are read in the order of
// requests, at most RecordWait for all of them, however many requests there are. A read that
// fails, or that the wait ends, ends the reads, and a record that does not decode is passed over;
// each request not read is answered what the process knew of it, held or not however old, and not
// held where it knew nothing. The error is the first read's that failed. A hold another process
// writes after a read that found none is found by the first read of its record once that read is
// fresh old.
func (w *Writer) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest, fresh time.Duration) ([]VerifyPlace, error) {
	places := make([]VerifyPlace, len(requests))
	now := w.store.clock.Now()
	since := now.Add(-fresh)
	kv := w.store.kv()
	read, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	var failed error
	stopped := false
	for i, request := range requests {
		head := request.Head
		record := Key(head.Owner, head.Repo, head.Number, head.SHA)
		key := verifyKeyPrefix + "." + record
		placed, written, current, hold, known := w.requests.place(key, request)
		places[i].Request, places[i].Written = placed, written
		if known {
			places[i].Held = hold.at
		}
		if !current || stopped || known && !hold.read.Before(since) {
			continue
		}
		learned := verifyHold{revision: request.Revision, stream: request.Stream, read: now}
		entry, err := kv.GetWithin(read, record)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			failed, stopped = cmp.Or(failed, err), true
			continue
		default:
			var held struct {
				Rev    uint64 `json:"verify_held_rev"`
				Stream int64  `json:"verify_held_stream"`
				At     int64  `json:"verify_held_at"`
			}
			if err := json.Unmarshal(entry.Value(), &held); err != nil {
				failed = cmp.Or(failed, fmt.Errorf("cistore: the record of %s does not decode: %w", record, err))
				continue
			}
			if held.Rev == request.Revision && held.Stream == request.Stream && held.At != 0 {
				learned.at = time.UnixMilli(held.At)
			}
		}
		w.requests.learnHold(key, learned)
		_, _, _, hold, _ = w.requests.place(key, request)
		places[i].Held = hold.at
	}
	return places, failed
}

func (z *summarizer) waitStream(ctx context.Context, logger *logging.Logger, head contracts.CIHead) int64 {
	read, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, z.store.kv())
	if err != nil {
		logger.Warn("checks verify stream not read",
			slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
		return 0
	}
	return stream
}
