package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// errStreamReset sends the writer back to setup, which records the reset and moves the checkpoint.
var errStreamReset = errors.New("notification stream was restored or recreated")

// errStoreBehind sends the writer back to setup, which takes the store's checkpoint and reads back
// what the durable acknowledged past it.
var errStoreBehind = errors.New("the store's newest checkpoint is older than the writer's: the store was restored")

const (
	reasonExpired   = "expired before covered; count unknown"
	reasonRestored  = "stream restored; count unknown"
	reasonRecreated = "stream recreated; count unknown"
)

// checkpointKey keys the checkpoint and the gaps by the stream's persistent id, which restore,
// reconcile and leader election keep, so a recreated stream's sequences start a checkpoint of
// their own.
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

// heldCheckpoint is a checkpoint as the writer holds it: its stream, coverage, last_seen with that
// message's stream timestamp, and the time of the newest checkpoint row it read or wrote.
type heldCheckpoint struct {
	stream     string
	covered    uint64
	lastSeen   uint64
	lastSeenAt time.Time
	at         time.Time
}

// setupCheckpoint is the checkpoint setup works from, and what it must still do with the replica
// the writer now writes.
type setupCheckpoint struct {
	heldCheckpoint
	// verify: that replica's newest row of the stream names verifySeq published at verifyAt, an
	// older or another last_seen than the one setup takes. Setup reads the stream at verifySeq: a
	// message there other than that row saw shows a restore the row, and the rows it holds, predate.
	verify    bool
	verifySeq uint64
	verifyAt  time.Time
	// behind: that replica holds a lower last_seen of the stream than the one setup takes, or no
	// row of it, so setup writes the checkpoint there.
	behind bool
}

// mergeCheckpoint is setup's rule for its checkpoint. held is what the writer holds from before a
// failure (no stream at a start); current is the newest row of the replica it now writes, when
// found; others are the newest rows of the other replicas that answered. It reports false when
// there is no checkpoint at all.
//   - Stream: the held one, or else that of the newest row by at.
//   - Coverage: the current row's, if it names the stream, else 0; a held checkpoint of the
//     stream can only lower it. That store vouches for no more than it holds.
//   - last_seen: the highest among the held checkpoint and every row of the stream, the newer by
//     at winning a tie, with that row's stream timestamp. A replica that lags hides nothing.
//   - at: the current row's, or none: a later rollback of that store is measured from it.
//   - verify and behind compare the current row with the last_seen setup takes.
func mergeCheckpoint(held heldCheckpoint, current checkpointRow, found bool, others []checkpointRow) (setupCheckpoint, bool) {
	rows := others
	if found {
		rows = append(slices.Clone(others), current)
	}
	merged := setupCheckpoint{heldCheckpoint: held}
	seenAt := held.at.UnixMilli()
	if held.stream == "" {
		var newest checkpointRow
		for _, row := range rows {
			if row.AtMillis >= newest.AtMillis {
				newest = row
			}
		}
		if newest.Stream == "" {
			return setupCheckpoint{}, false
		}
		merged.heldCheckpoint, seenAt = heldCheckpoint{stream: newest.Stream}, 0
	}
	stored := found && current.Stream == merged.stream
	merged.covered = 0
	if stored {
		merged.covered = current.Covered
		if held.stream != "" {
			merged.covered = min(held.covered, current.Covered)
		}
	}
	merged.at = time.Time{}
	if found {
		merged.at = time.UnixMilli(current.AtMillis)
	}
	for _, row := range rows {
		if row.Stream == merged.stream && (row.LastSeen > merged.lastSeen || row.LastSeen == merged.lastSeen && row.AtMillis > seenAt) {
			merged.lastSeen, merged.lastSeenAt, seenAt = row.LastSeen, time.Unix(0, row.LastSeenNS).UTC(), row.AtMillis
		}
	}
	storedSeen := uint64(0)
	if stored {
		storedSeen = current.LastSeen
		currentAt := time.Unix(0, current.LastSeenNS).UTC()
		if current.LastSeen < merged.lastSeen || !currentAt.Equal(merged.lastSeenAt) {
			merged.verify, merged.verifySeq, merged.verifyAt = true, current.LastSeen, currentAt
		}
	}
	merged.behind = storedSeen < merged.lastSeen
	return merged, true
}

type checkpointRow struct {
	Stream     string `json:"stream"`
	Covered    uint64 `json:"covered_through,string"`
	LastSeen   uint64 `json:"last_seen,string"`
	LastSeenNS int64  `json:"last_seen_ns,string"`
	AtMillis   int64  `json:"at_ms,string"`
}

const checkpointQuery = "SELECT stream,toString(covered_through) AS covered_through,toString(last_seen) AS last_seen,toString(toUnixTimestamp64Nano(last_seen_published_at)) AS last_seen_ns,toString(toUnixTimestamp64Milli(at)) AS at_ms FROM events.writer_checkpoint FINAL WHERE startsWith(stream, '" + streamName + "@') ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"

// otherReplicaWait bounds the checkpoint read of each replica the writer does not write, so one
// that hangs delays setup by that much and no more.
const otherReplicaWait = 5 * time.Second

// loadCheckpoint reads the newest checkpoint row of the replica the writer now writes.
func (w *writer) loadCheckpoint(ctx context.Context) (checkpointRow, bool, error) {
	body, err := w.clickhouse.query(ctx, checkpointQuery)
	if err != nil {
		return checkpointRow{}, false, err
	}
	return decodeCheckpoint(body)
}

func decodeCheckpoint(body []byte) (checkpointRow, bool, error) {
	var row checkpointRow
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return row, false, nil
	}
	if err := json.Unmarshal(body, &row); err != nil {
		return row, false, fmt.Errorf("decode checkpoint: %w", err)
	}
	return row, true, nil
}

// readCheckpoint takes the checkpoint setup works from (mergeCheckpoint) out of the one the writer
// holds, the newest row of the replica it now writes and those of the other replicas that answer,
// and holds it. After a failover, or at a start, the replica the writer writes can lag the one it
// last wrote, by some sequences, by a whole stream or across a restore, and its older row would
// hide sequences the writer saw. A replica that does not answer is skipped, so the writer still
// starts with one replica down.
func (w *writer) readCheckpoint(ctx context.Context) (setupCheckpoint, bool, error) {
	current, found, err := w.loadCheckpoint(ctx)
	if err != nil {
		return setupCheckpoint{}, false, err
	}
	held := heldCheckpoint{stream: w.stream, covered: w.covered, lastSeen: w.lastSeen, lastSeenAt: w.lastSeenAt, at: w.checkpointAt}
	merged, ok := mergeCheckpoint(held, current, found, w.otherCheckpoints(ctx))
	w.stream, w.covered, w.lastSeen, w.lastSeenAt, w.checkpointAt = merged.stream, merged.covered, merged.lastSeen, merged.lastSeenAt, merged.at
	return merged, ok, nil
}

// otherCheckpoints reads the newest checkpoint row of each replica the writer does not write,
// skipping one that does not answer within otherReplicaWait. It moves the writer to no replica.
func (w *writer) otherCheckpoints(ctx context.Context) []checkpointRow {
	var rows []checkpointRow
	for i, replica := range w.clickhouse.urls {
		if i == w.clickhouse.current {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, otherReplicaWait)
		body, err := w.clickhouse.send(readCtx, replica, nil, []byte(checkpointQuery))
		cancel()
		var row checkpointRow
		var ok bool
		if err == nil {
			row, ok, err = decodeCheckpoint(body)
		}
		if err != nil {
			slog.Warn("clickhouse replica's checkpoint not read; setup goes on without it", "replica", i, "error", err)
			continue
		}
		if ok {
			rows = append(rows, row)
		}
	}
	return rows
}

// checkStore refuses to go on when the store holds an older checkpoint than the newest the writer
// read or wrote there, or none: a restore of the store, which no request of the writer's need see
// fail, took its rows back too. The writer's own checkpoint would cover what the store lost.
func (w *writer) checkStore(ctx context.Context) error {
	if w.checkpointAt.IsZero() {
		return nil
	}
	row, found, err := w.loadCheckpoint(ctx)
	if err != nil {
		return err
	}
	if !found || time.UnixMilli(row.AtMillis).Before(w.checkpointAt) {
		return errStoreBehind
	}
	return nil
}

// setup runs at start and after every failure: it takes the checkpoint from the replica the
// writer now writes and the other replicas that answer (readCheckpoint), records a restore or
// recreation of the stream, creates the durable when it is gone, and reads back what the durable
// acknowledged past the checkpoint's coverage, which a store restored from a backup no longer holds.
func (w *writer) setup(ctx context.Context) error {
	merged, found, err := w.readCheckpoint(ctx)
	if err != nil {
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
	if found {
		reason, err := w.streamReset(ctx, info)
		// The replica the writer writes can hold rows from before a restore of the stream that the
		// last_seen setup takes postdates: its own last_seen then holds another message than the one
		// it saw. Whatever coverage setup kept, that replica lacks the messages at the reused
		// sequences, and a reset reads them back into it.
		if err == nil && reason == "" && merged.verify && merged.verifySeq >= max(info.State.FirstSeq, 1) {
			reason, err = w.replacedAt(ctx, merged.verifySeq, merged.verifyAt)
		}
		if err != nil {
			return err
		}
		switch {
		case reason != "":
			err = w.reset(ctx, info, reason)
		case info.State.LastSeq > w.lastSeen:
			err = w.storeLastSeen(ctx, info.State.LastSeq, info.State.LastTime)
		case merged.behind:
			// A last_seen the writer kept from a failed write, or read from another replica, goes to
			// the replica it now writes, so a restart still has it.
			err = w.storeCheckpoint(ctx, w.covered, w.lastSeen, w.lastSeenAt)
		}
		if err != nil {
			return err
		}
	} else {
		covered := uint64(0)
		// With no durable this is the first start, which covers what expired before it. A durable
		// with no checkpoint acknowledged messages the store holds no record of, so all it passed
		// is read back.
		if _, err := w.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.Context(ctx)); errors.Is(err, nats.ErrConsumerNotFound) {
			if info.State.FirstSeq > 0 {
				covered = info.State.FirstSeq - 1
			}
		} else if err != nil {
			return err
		}
		// The writer holds a checkpoint only once one is stored.
		w.stream = checkpointKey(id)
		if err := w.storeCheckpoint(ctx, covered, info.State.LastSeq, info.State.LastTime); err != nil {
			w.stream = ""
			return err
		}
	}
	consumer, err := w.js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: natsgrant.EventStoreDurable, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters, AckWait: 10 * time.Second}, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("create consumer: %w", err)
	}
	if floor := consumer.AckFloor.Stream; floor > w.covered {
		return w.readBack(ctx, floor)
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

// reset records the range seen past coverage as a gap, unless it is empty, and moves the
// checkpoint to the stream's current position. Coverage never stays above the stream's first
// sequence, so a restored stream's reused sequences are counted again.
func (w *writer) reset(ctx context.Context, info *nats.StreamInfo, reason string) error {
	if w.covered < w.lastSeen {
		if err := w.writeGap(ctx, w.covered+1, w.lastSeen, reason); err != nil {
			return err
		}
	}
	id, err := streamID(info)
	if err != nil {
		return err
	}
	covered, held := uint64(0), w.stream
	if key := checkpointKey(id); key != w.stream {
		w.stream = key
	} else if first := info.State.FirstSeq; first > 0 {
		covered = min(w.covered, first-1)
	}
	if err := w.storeCheckpoint(ctx, covered, info.State.LastSeq, info.State.LastTime); err != nil {
		// Until the new position is stored, the held checkpoint stays the old stream's.
		w.stream = held
		return err
	}
	return nil
}

// readBack stores each captured message from past the checkpoint's coverage through the
// durable's acknowledgement floor, which the durable delivers no more, and records one gap for the
// sequences from past the coverage that the stream no longer holds, past the floor too.
func (w *writer) readBack(ctx context.Context, through uint64) error {
	from := w.covered + 1
	rows := w.rows[:0]
	for _, filter := range captureFilters {
		for seq := from; seq <= through; {
			msg, err := w.stored(ctx, filter, seq)
			if errors.Is(err, nats.ErrMsgNotFound) || err == nil && msg.Sequence > through {
				break
			}
			if err != nil {
				return fmt.Errorf("read back %s from %d: %w", filter, seq, err)
			}
			rows = append(rows, busRow{seq: msg.Sequence, subject: msg.Subject, at: msg.Time, raw: msg.Data})
			if len(rows) == fetchBatch {
				if err := w.insertAndCheckpoint(ctx, rows); err != nil {
					return err
				}
				rows = rows[:0]
			}
			seq = msg.Sequence + 1
		}
	}
	w.rows = rows
	if len(rows) > 0 {
		if err := w.insertAndCheckpoint(ctx, rows); err != nil {
			return err
		}
	}
	// Read after the messages, so a sequence that left the stream while they were read is in the gap.
	info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	covered := through
	if first := info.State.FirstSeq; first > from {
		if err := w.writeGap(ctx, from, first-1, reasonExpired); err != nil {
			return err
		}
		covered = max(covered, first-1)
	}
	return w.storeCheckpoint(ctx, covered, max(w.lastSeen, covered), w.lastSeenAt)
}

// storeLastSeen writes the checkpoint with last_seen raised to seq, published at at. When the
// write fails the writer still keeps what it saw: the next setup carries it to whichever replica
// answers, where a stream reset found then needs it for the gap.
func (w *writer) storeLastSeen(ctx context.Context, seq uint64, at time.Time) error {
	if err := w.storeCheckpoint(ctx, w.covered, seq, at); err != nil {
		w.lastSeen, w.lastSeenAt = seq, at.UTC()
		return err
	}
	return nil
}

func (w *writer) storeCheckpoint(ctx context.Context, covered, lastSeen uint64, lastSeenAt time.Time) error {
	if err := w.checkStore(ctx); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	for !now.After(w.checkpointAt) {
		if !pause(ctx, time.Millisecond) {
			return ctx.Err()
		}
		now = time.Now().UTC().Truncate(time.Millisecond)
	}
	if lastSeenAt.IsZero() {
		lastSeenAt = time.Unix(0, 0)
	}
	lastSeenAt = lastSeenAt.UTC()
	body, err := json.Marshal(struct {
		Stream     string `json:"stream"`
		Covered    uint64 `json:"covered_through"`
		Last       uint64 `json:"last_seen"`
		LastSeenAt string `json:"last_seen_published_at"`
		At         string `json:"at"`
	}{w.stream, covered, lastSeen, lastSeenAt.Format(publishedLayout), now.Format(millisLayout)})
	if err != nil {
		return err
	}
	if err := w.clickhouse.insert(ctx, "writer_checkpoint", append(body, '\n')); err != nil {
		return err
	}
	w.covered, w.lastSeen, w.lastSeenAt, w.checkpointAt = covered, lastSeen, lastSeenAt, now
	return nil
}

func (w *writer) writeGap(ctx context.Context, first, last uint64, reason string) error {
	body, err := json.Marshal(struct {
		Stream string `json:"stream"`
		First  uint64 `json:"first_seq"`
		Last   uint64 `json:"last_seq"`
		At     string `json:"found_at"`
		Reason string `json:"reason"`
	}{w.stream, first, last, time.Now().UTC().Format(millisLayout), reason})
	if err != nil {
		return err
	}
	return w.clickhouse.insert(ctx, "gaps", append(body, '\n'))
}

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
		if err := w.writeGap(ctx, first, last, reasonExpired); err != nil {
			return err
		}
	}
	if next > w.covered {
		return w.storeCheckpoint(ctx, next, w.lastSeen, w.lastSeenAt)
	}
	return nil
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
