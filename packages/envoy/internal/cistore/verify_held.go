package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

func (w *Writer) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	return w.markVerifyHold(ctx, head, revision, stream, 0)
}

// MarkDeferred holds the verify answer at revision in stream until a GitHub rate limit ends,
// without claiming a whole read or authorizing a settlement. The same record and stream guards
// as MarkHeld apply. Within a revision and stream, a deferral keeps the later deadline; an equal
// or earlier deadline leaves the record untouched. Like MarkHeld, it answers whether it changed
// the record.
func (w *Writer) MarkDeferred(ctx context.Context, head contracts.CIHead, revision uint64, stream int64, until time.Time) (bool, error) {
	return w.markVerifyHold(ctx, head, revision, stream, until.UnixMilli())
}

func (w *Writer) markVerifyHold(ctx context.Context, head contracts.CIHead, revision uint64, stream, until int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	at := w.store.clock.Now().UnixMilli()
	_, _, marked, err := w.casHead(ctx, kv, head, func(st *State) (bool, error) {
		if st.VerifyHeldStream == stream {
			if revision < st.VerifyHeldRev {
				return false, nil
			}
			if revision == st.VerifyHeldRev {
				if until != 0 && until <= st.VerifyDeferredUntil {
					return false, nil
				}
				if until == 0 && st.VerifyDeferredUntil == 0 && at == st.VerifyHeldAt {
					return false, nil
				}
			}
		}
		st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream, at
		st.VerifyDeferredUntil = until
		return true, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err == nil && marked {
		held := time.UnixMilli(at)
		w.requests.learnHold(verifyKey(head.Owner, head.Repo, head.Number, head.SHA), verifyHold{revision: revision, stream: stream, at: held})
	}
	return marked, err
}

// VerifyPlace is a verify request's queue position and whether its exact revision was answered.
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
	Held     time.Time
	Answered bool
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
// The process keeps each request's last known hold, its absence included, while the watch holds
// that request. A request the watch holds at another revision or stream is placed as that request,
// by its write, with no read. Current requests' records are refreshed, unknown first and then least
// recently refreshed first, in request order for ties, within one shared RecordWait. Successful
// refreshes advance a process-local ordinal, so later batches reach the unread tail even when
// clock values tie. A read failure ends the reads; a record that does not decode, or that the
// stream's leader lists and cannot read, is passed over, since it stays first among the unread.
// Each request not refreshed keeps its last known place, or its write where nothing is known.
// The result retains input order, and the error is the first read or decoding failure.
func (w *Writer) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest) ([]VerifyPlace, error) {
	places := make([]VerifyPlace, len(requests))
	type refresh struct {
		index int
		read  uint64
		key   string
	}
	pending := make([]refresh, 0, len(requests))
	kv := w.store.kv()
	read, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	for i, request := range requests {
		head := request.Head
		key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
		placed, written, current, hold, known := w.requests.place(key, request)
		places[i].Request, places[i].Written = placed, written
		var order uint64
		if known {
			places[i].Held = hold.at
			order = hold.read
		}
		if current {
			pending = append(pending, refresh{index: i, read: order, key: key})
		}
	}
	slices.SortStableFunc(pending, func(a, b refresh) int { return cmp.Compare(a.read, b.read) })
	var failed error
	for _, next := range pending {
		request := requests[next.index]
		record := next.key[len(verifyKeyPrefix)+1:]
		learned := verifyHold{revision: request.Revision, stream: request.Stream}
		entry, err := kv.GetListedFromLeader(read, record)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, bus.ErrUnreadableSubject):
			failed = cmp.Or(failed, err)
			continue
		case err != nil:
			failed = cmp.Or(failed, err)
			return places, failed
		default:
			var stamp struct {
				HeldRev        uint64 `json:"verify_held_rev"`
				HeldStream     int64  `json:"verify_held_stream"`
				HeldAt         int64  `json:"verify_held_at"`
				VerifiedRev    uint64 `json:"verified_rev"`
				VerifiedStream int64  `json:"verified_stream"`
			}
			if err := json.Unmarshal(entry.Value(), &stamp); err != nil {
				failed = cmp.Or(failed, fmt.Errorf("cistore: the record of %s does not decode: %w", record, err))
				continue
			}
			if stamp.HeldRev == request.Revision && stamp.HeldStream == request.Stream && stamp.HeldAt != 0 {
				learned.at = time.UnixMilli(stamp.HeldAt)
			}
			places[next.index].Answered = request.Revision != 0 && stamp.VerifiedRev == request.Revision &&
				stamp.VerifiedStream == request.Stream && stamp.VerifiedRev < entry.Revision()
		}
		w.requests.learnHold(next.key, learned)
		_, _, _, hold, _ := w.requests.place(next.key, request)
		places[next.index].Held = hold.at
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
