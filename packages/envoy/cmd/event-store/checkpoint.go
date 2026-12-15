package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// errStreamReset sends the writer back to setup, which records the reset and moves the checkpoint.
var errStreamReset = errors.New("notification stream was restored or recreated")

// errStoreBehind sends the writer back to setup, which takes the store's coverage and reads back
// what the durable acknowledged past it.
var errStoreBehind = errors.New("the serving replica's own coverage row is older than the writer's, or gone: the store was restored")

const (
	reasonExpired   = "expired before covered; count unknown"
	reasonRestored  = "stream restored; count unknown"
	reasonRecreated = "stream recreated; count unknown"
)

// checkpointKey keys the coverage rows and the gaps by the stream's persistent id, which restore,
// reconcile and leader election keep, so a recreated stream's sequences start coverage of their own.
func checkpointKey(id string) string {
	return streamName + "@" + id
}

func streamID(info *nats.StreamInfo) (string, error) {
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return "", bus.ErrNoStreamID
	}
	return id, nil
}

// nanos is t in Unix nanoseconds, 0 for no time.
func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func checkpointDecision(covered, first, last uint64, caughtUp bool) (uint64, uint64, uint64) {
	var gapFirst, gapLast uint64
	if first > covered && first-covered > 1 {
		gapFirst, gapLast = covered+1, first-1
		covered = gapLast
	}
	if caughtUp && last > covered {
		covered = last
	}
	return gapFirst, gapLast, covered
}

// setup runs at start and after every failure. It reads each address's replica once, takes the
// checkpoint from the serving replica's own row and every row of every replica that answers
// (readCoverage), writes a reset whose writes failed, proves that own row (guard), closes the rows
// of streams a recreation left behind (closeStreams), records a restore or recreation of the
// stream, creates the durable when it is gone, and starts a read-back of what the durable
// acknowledged past the coverage, which the serve loop runs between delivered batches.
func (w *writer) setup(ctx context.Context) error {
	w.readBack = nil
	if err := w.clickhouse.identifyAll(ctx); err != nil {
		return err
	}
	if err := w.clickhouse.choose(); err != nil {
		return err
	}
	info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	id, err := streamID(info)
	if err != nil {
		return err
	}
	merged, closed, found, err := w.readCoverage(ctx, checkpointKey(id))
	if err != nil {
		return err
	}
	if found {
		// Compared before setup writes any row.
		ownWritten := merged.ownFound && w.wrote(merged.own)
		// A reset whose writes failed goes first, before any other row, on whichever replica setup
		// now serves.
		if w.pendingReset != nil {
			if err := w.writeReset(ctx); err != nil {
				return err
			}
		}
		synced, err := w.guard(ctx, merged.own, merged.ownFound)
		if err != nil {
			return err
		}
		if err := w.closeStreams(ctx, closed, synced); err != nil {
			return err
		}
		reason, err := w.streamReset(ctx, info)
		// The serving replica's own row can predate a restore of the stream that the last_seen setup
		// takes postdates: the message at its own last_seen is then another than the one it saw, and
		// whatever coverage setup kept, that replica lacks the messages at the reused sequences. Where
		// that last_seen has left the stream, nothing shows whether it was, so that replica vouches
		// for nothing and the read-back records the potential gap. Unless this process wrote that
		// very row: it has watched the stream since, and a restore it found since lowered that
		// replica's row in a later write (reset, kept pending until written), so the row would not
		// be its last. A row it only read, and every row at a cold start, takes the wide rule. This
		// keeps no coverage the guard set to 0, and the read at the anchor runs whenever the anchor
		// is in the stream. What it cannot see, nor can any rule of a running writer: a same-id
		// restore followed by a purge past last_seen before any check of the writer reads the stream.
		if err == nil && reason == "" && merged.anchor {
			if merged.own.LastSeen >= max(info.State.FirstSeq, 1) {
				reason, err = w.replacedAt(ctx, merged.own.LastSeen, merged.own.lastSeenAt())
			} else if !ownWritten {
				w.covered = 0
			}
		}
		if err != nil {
			return err
		}
		switch {
		case reason != "":
			err = w.reset(ctx, info, reason)
		case info.State.LastSeq > w.lastSeen:
			err = w.storeLastSeen(ctx, info.State.LastSeq, info.State.LastTime)
		case merged.write:
			// A last_seen the writer kept from a failed write, or read from another row, goes to the
			// serving replica's own row, so a restart still has it.
			err = w.storeCoverage(ctx, w.covered, w.lastSeen, w.lastSeenAt)
		}
		if err != nil {
			return err
		}
	} else {
		covered := uint64(0)
		// With no durable this is the first start, which covers what expired before it. A durable
		// with no coverage acknowledged messages the store holds no record of, so all it passed is
		// read back.
		if _, err := w.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.Context(ctx)); errors.Is(err, nats.ErrConsumerNotFound) {
			if info.State.FirstSeq > 0 {
				covered = info.State.FirstSeq - 1
			}
		} else if err != nil {
			return err
		}
		// The writer holds a checkpoint only once one is stored.
		w.stream, w.keys = checkpointKey(id), map[string]coverageRow{}
		if err := w.storeCoverage(ctx, covered, info.State.LastSeq, info.State.LastTime); err != nil {
			w.stream = ""
			return err
		}
	}
	consumer, err := w.js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: natsgrant.EventStoreDurable, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters, AckWait: 10 * time.Second}, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("create consumer: %w", err)
	}
	if floor := consumer.AckFloor.Stream; floor > w.covered {
		w.readBack = &readBackRange{from: w.covered + 1, through: floor, next: w.covered + 1}
	}
	return nil
}

// streamReset names how the stream behind the checkpoint was reset, or returns "": a new
// persistent id is a recreation; a last sequence below last_seen, or another message at
// last_seen than the one seen there, is a restore.
func (w *writer) streamReset(ctx context.Context, info *nats.StreamInfo) (string, error) {
	id, err := streamID(info)
	if err != nil {
		return "", err
	}
	if checkpointKey(id) != w.stream {
		return reasonRecreated, nil
	}
	if info.State.LastSeq < w.lastSeen {
		return reasonRestored, nil
	}
	if w.lastSeen == 0 || w.lastSeen < info.State.FirstSeq {
		return "", nil
	}
	// A restore whose new messages passed last_seen before the writer read the stream shows only
	// here: the message at last_seen carries a later stream timestamp than the one seen.
	return w.replacedAt(ctx, w.lastSeen, w.lastSeenAt)
}

// replacedAt reports a restore when the stream holds another message at seq than the one seen
// there, published at at. A first message past seq means the one at it was deleted, which is no
// restore.
func (w *writer) replacedAt(ctx context.Context, seq uint64, at time.Time) (string, error) {
	msg, err := w.stored(ctx, ">", seq)
	if errors.Is(err, nats.ErrMsgNotFound) || err == nil && msg.Sequence != seq {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !msg.Time.Equal(at) {
		return reasonRestored, nil
	}
	return "", nil
}

// resetPlan is what a reset writes: a gap over the range seen past coverage, when that range is
// not empty, and the own row that moves the checkpoint to the stream's position when the reset
// was found, its coverage below the stream's first sequence then.
type resetPlan struct {
	gap *gapRange
	own coverageRow
}

type gapRange struct {
	stream      string
	first, last uint64
	reason      string
}

// reset records the range seen past coverage as a gap, unless it is empty, and moves the
// checkpoint to the stream's current position. Coverage never stays above the stream's first
// sequence, so a restored stream's reused sequences are counted again. After a restore every
// other replica key the writer knows gets its row lowered in the same insert, since none of them
// was proven to hold the reused sequences' new messages; a lowered row takes the reset's last_seen
// only once that replica holds the gap row (its gaps SYNC returned), so a replica that lacks the
// gap still names the old last_seen and finds the restore again. A recreation writes no row of
// another key: rows of the old stream lend nothing to the new one. A reset whose writes fail stays
// pending, and the next setup writes it, on whichever replica it serves: a purge past last_seen
// before then would leave nothing that finds the restore again.
func (w *writer) reset(ctx context.Context, info *nats.StreamInfo, reason string) error {
	id, err := streamID(info)
	if err != nil {
		return err
	}
	plan := resetPlan{own: coverageRow{Stream: checkpointKey(id), LastSeen: info.State.LastSeq, LastSeenNS: nanos(info.State.LastTime)}}
	if w.covered < w.lastSeen {
		plan.gap = &gapRange{stream: w.stream, first: w.covered + 1, last: w.lastSeen, reason: reason}
	}
	if first := info.State.FirstSeq; plan.own.Stream == w.stream && first > 0 {
		plan.own.Covered = min(w.covered, first-1)
	}
	w.pendingReset = &plan
	return w.writeReset(ctx)
}

// writeReset writes the pending reset through the serving replica and then holds its checkpoint.
func (w *writer) writeReset(ctx context.Context) error {
	plan := w.pendingReset
	if g := plan.gap; g != nil {
		if err := w.writeGap(ctx, g.stream, g.first, g.last, g.reason); err != nil {
			return err
		}
	}
	serving := w.clickhouse.serving()
	own := plan.own
	own.Replica = serving
	held, heldOwn := w.keys[serving]
	var err error
	if own.Stream == w.stream && heldOwn {
		own.BusBlock, own.GapsBlock = held.BusBlock, held.GapsBlock
	} else if own.BusBlock, own.GapsBlock, err = w.clickhouse.blocks(ctx, w.clickhouse.current); err != nil {
		return err
	}
	rows := []coverageRow{own}
	if own.Stream == w.stream {
		rows[0].Covered = min(own.Covered, w.covered)
		rows = append(rows, w.lowered(ctx, rows[0], plan.gap != nil)...)
	}
	if err := w.insertCoverage(ctx, rows); err != nil {
		return err
	}
	w.pendingReset = nil
	if rows[0].Stream != w.stream {
		w.stream, w.keys = rows[0].Stream, map[string]coverageRow{serving: rows[0]}
	}
	w.covered, w.lastSeen, w.lastSeenAt = rows[0].Covered, rows[0].LastSeen, rows[0].lastSeenAt()
	return nil
}

// lowered is the row of each other replica key the writer knows, lowered to the reset's coverage.
func (w *writer) lowered(ctx context.Context, own coverageRow, wroteGap bool) []coverageRow {
	known := maps.Clone(w.known)
	if known == nil {
		known = map[string]bool{}
	}
	addresses := map[string]int{}
	for i := range w.clickhouse.urls {
		if macro := w.clickhouse.identity(i).macro; macro != "" {
			known[macro], addresses[macro] = true, i
		}
	}
	for key := range w.keys {
		known[key] = true
	}
	delete(known, own.Replica)
	holds := map[string]bool{}
	if wroteGap {
		synced := map[string]error{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for key := range known {
			i, ok := addresses[key]
			if !ok {
				continue
			}
			wg.Go(func() {
				syncCtx, cancel := context.WithTimeout(ctx, 2*replicaWait)
				defer cancel()
				err := w.clickhouse.syncTable(syncCtx, i, "gaps")
				mu.Lock()
				synced[key] = err
				mu.Unlock()
			})
		}
		wg.Wait()
		for key, err := range synced {
			holds[key] = err == nil
			w.clickhouse.forget(addresses[key], err)
		}
	}
	var rows []coverageRow
	for _, key := range slices.Sorted(maps.Keys(known)) {
		kept := w.keys[key]
		row := coverageRow{Stream: own.Stream, Replica: key, Covered: min(own.Covered, kept.Covered), LastSeen: kept.LastSeen, LastSeenNS: kept.LastSeenNS, BusBlock: kept.BusBlock, GapsBlock: kept.GapsBlock}
		if !wroteGap || holds[key] {
			row.LastSeen, row.LastSeenNS = own.LastSeen, own.LastSeenNS
		}
		rows = append(rows, row)
	}
	return rows
}

// readBackRange is a read-back setup started: each captured message from past the coverage
// through the durable's acknowledgement floor, which the durable delivers no more. The serve loop
// reads it one batch at a time between delivered batches, whose sequences lie above the floor.
type readBackRange struct {
	from, through uint64
	filter        int
	next          uint64
}

// readBackStep stores the next batch of the read-back. After the last, it records one gap for the
// sequences from past the coverage that the stream no longer holds, past the floor too, raises
// coverage and brings the other replicas' rows up to it.
func (w *writer) readBackStep(ctx context.Context) error {
	r := w.readBack
	rows := w.rows[:0]
	for r.filter < len(captureFilters) && len(rows) < fetchBatch {
		if r.next > r.through {
			r.filter, r.next = r.filter+1, r.from
			continue
		}
		msg, err := w.stored(ctx, captureFilters[r.filter], r.next)
		if errors.Is(err, nats.ErrMsgNotFound) || err == nil && msg.Sequence > r.through {
			r.filter, r.next = r.filter+1, r.from
			continue
		}
		if err != nil {
			return fmt.Errorf("read back %s from %d: %w", captureFilters[r.filter], r.next, err)
		}
		rows = append(rows, busRow{seq: msg.Sequence, subject: msg.Subject, at: msg.Time, raw: msg.Data})
		r.next = msg.Sequence + 1
	}
	w.rows = rows
	if len(rows) > 0 {
		if err := w.insertAndCheckpoint(ctx, rows); err != nil {
			return err
		}
	}
	if r.filter < len(captureFilters) {
		return nil
	}
	// Read after the messages, so a sequence that left the stream while they were read is in the gap.
	info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	covered := r.through
	if first := info.State.FirstSeq; first > r.from {
		if err := w.writeGap(ctx, w.stream, r.from, first-1, reasonExpired); err != nil {
			return err
		}
		covered = max(covered, first-1)
	}
	if err := w.storeCoverage(ctx, covered, max(w.lastSeen, covered), w.lastSeenAt); err != nil {
		return err
	}
	w.readBack = nil
	return w.syncPeers(ctx)
}

// storeLastSeen writes the own row with last_seen raised to seq, published at at. When the write
// fails the writer still keeps what it saw: the next setup carries it to whichever replica
// answers, where a stream reset found then needs it for the gap.
func (w *writer) storeLastSeen(ctx context.Context, seq uint64, at time.Time) error {
	if err := w.storeCoverage(ctx, w.covered, seq, at); err != nil {
		w.lastSeen, w.lastSeenAt = seq, at.UTC()
		return err
	}
	return nil
}

func (w *writer) writeGap(ctx context.Context, stream string, first, last uint64, reason string) error {
	body, err := json.Marshal(struct {
		Stream string `json:"stream"`
		First  uint64 `json:"first_seq"`
		Last   uint64 `json:"last_seq"`
		At     string `json:"found_at"`
		Reason string `json:"reason"`
	}{stream, first, last, time.Now().UTC().Format(millisLayout), reason})
	if err != nil {
		return err
	}
	return w.clickhouse.insert(ctx, "gaps", append(body, '\n'))
}

// checkCoverage records what expired before it was covered, raises coverage when the durable has
// delivered and acknowledged every captured message the stream holds, and then brings the other
// replicas' rows up to the serving replica's.
func (w *writer) checkCoverage(ctx context.Context) error {
	if err := w.checkStore(ctx); err != nil {
		return err
	}
	snapshot, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	if reason, err := w.streamReset(ctx, snapshot); err != nil {
		return err
	} else if reason != "" {
		return errStreamReset
	}
	if snapshot.State.LastSeq > w.lastSeen {
		if err := w.storeLastSeen(ctx, snapshot.State.LastSeq, snapshot.State.LastTime); err != nil {
			return err
		}
	}
	consumer, err := w.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read consumer: %w", err)
	}
	caughtUp := consumer.NumPending == 0 && consumer.NumAckPending == 0
	if caughtUp {
		if caughtUp, err = w.allDelivered(ctx, consumer.Delivered.Stream, snapshot.State.LastSeq); err != nil {
			return err
		}
	}
	// Read after the stored messages, so a message that left the stream while they were read is in
	// the gap.
	current, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	if reason, err := w.streamReset(ctx, current); err != nil {
		return err
	} else if reason != "" {
		return errStreamReset
	}
	first, last, next := checkpointDecision(w.covered, current.State.FirstSeq, snapshot.State.LastSeq, caughtUp)
	if first != 0 {
		if err := w.writeGap(ctx, w.stream, first, last, reasonExpired); err != nil {
			return err
		}
	}
	if next > w.covered {
		if err := w.storeCoverage(ctx, next, w.lastSeen, w.lastSeenAt); err != nil {
			return err
		}
	}
	return w.syncPeers(ctx)
}

// allDelivered reports whether the stream itself holds no captured message past delivered through
// last. A pending count of zero does not show it: nats-server acknowledges a publish before the
// durable counts the message, and a clustered durable's leader counts it only once its own copy of
// the stream has applied it. A stored-message read is answered by the stream's leader, which holds
// every message it acknowledged.
func (w *writer) allDelivered(ctx context.Context, delivered, last uint64) (bool, error) {
	if delivered >= last {
		return true, nil
	}
	for _, filter := range captureFilters {
		msg, err := w.stored(ctx, filter, delivered+1)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read %s past delivered %d: %w", filter, delivered, err)
		}
		if msg.Sequence <= last {
			return false, nil
		}
	}
	return true, nil
}
