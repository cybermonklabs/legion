package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

const streamName = bus.Stream

// The capture families, each a subject filter.
const (
	legionFamily   = "notifications.legion.>"
	dispatchFamily = "notifications.dispatch.>"
	githubFamily   = "notifications.github.>"
)

// captureFilters are the subjects the writer stores, as the durable's filters and as the
// read-back's subject filters.
var captureFilters = []string{legionFamily, dispatchFamily, githubFamily}

// fetchBatch is the most messages one insert carries.
const fetchBatch = 256

const (
	publishedLayout = "2006-01-02 15:04:05.000000000"
	millisLayout    = "2006-01-02 15:04:05.000"
)

type writer struct {
	js     nats.JetStreamContext
	stored func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	// stream keys the coverage rows and the gaps: the stream name and its persistent id.
	stream     string
	clickhouse clickhouse
	covered    uint64
	lastSeen   uint64
	lastSeenAt time.Time
	// lastAt is the newest at of any coverage row the writer read or wrote.
	lastAt time.Time
	// keys holds the newest row of each replica key of the stream that the writer read or wrote;
	// the serving replica's is the one read there or written since, whose at is the rollback time.
	keys map[string]coverageRow
	// known is every replica key a row the writer read names.
	known map[string]bool
	// written is the last row this process wrote for each (stream, replica).
	written map[coverageKey]coverageRow
	// pendingReset is a reset whose writes failed; setup writes it before anything else it decides.
	pendingReset *resetPlan
	readBack     *readBackRange
	rows         []busRow
	body         []byte
}

// busRow is one stored message: its stream sequence, subject, stream timestamp and bytes.
type busRow struct {
	seq     uint64
	subject string
	at      time.Time
	raw     []byte
}

func appendJSONString(dst []byte, data []byte) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for _, b := range data {
		switch {
		case b == '"' || b == '\\':
			dst = append(dst, '\\', b)
		case b < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&15])
		default:
			dst = append(dst, b)
		}
	}
	return append(dst, '"')
}

func (w *writer) insertRows(ctx context.Context, rows []busRow) error {
	written := time.Now().UTC().Format(millisLayout)
	body := w.body[:0]
	for _, row := range rows {
		body = append(body, `{"stream":"`+streamName+`","stream_seq":`...)
		body = strconv.AppendUint(body, row.seq, 10)
		body = append(body, `,"subject":`...)
		body = appendJSONString(body, []byte(row.subject))
		body = append(body, `,"published_at":"`...)
		body = row.at.UTC().AppendFormat(body, publishedLayout)
		body = append(body, `","written_at":"`...)
		body = append(body, written...)
		body = append(body, `","raw":`...)
		body = appendJSONString(body, row.raw)
		body = append(body, '}', '\n')
	}
	w.body = body
	return w.clickhouse.insert(ctx, "bus", body)
}

// insertAndCheckpoint inserts rows and then writes the own row again. A backup taken after the
// newest own row and before this insert holds a row as new as the writer's; the write after the
// insert makes a restore of that backup show as older.
func (w *writer) insertAndCheckpoint(ctx context.Context, rows []busRow) error {
	if err := w.insertRows(ctx, rows); err != nil {
		return err
	}
	return w.storeCoverage(ctx, w.covered, w.lastSeen, w.lastSeenAt)
}

func (w *writer) insertAndAck(ctx context.Context, messages []*nats.Msg) error {
	if len(messages) == 0 {
		return nil
	}
	rows := w.rows[:0]
	restored := false
	seen, seenAt := w.lastSeen, w.lastSeenAt
	for _, msg := range messages {
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		if meta.Stream != streamName {
			return fmt.Errorf("unexpected stream %q", meta.Stream)
		}
		row := busRow{seq: meta.Sequence.Stream, subject: msg.Subject, at: meta.Timestamp, raw: msg.Data}
		// A message published after the last one seen cannot hold a sequence at or below it unless
		// a restore reused the sequence.
		if row.seq <= w.lastSeen && row.at.After(w.lastSeenAt) {
			restored = true
		}
		if row.seq > seen {
			seen, seenAt = row.seq, row.at
		}
		rows = append(rows, row)
	}
	w.rows = rows
	if restored {
		info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
		if err != nil {
			return err
		}
		id, err := streamID(info)
		if err != nil {
			return err
		}
		// A reset lowers coverage under a running read-back, whose range starts above it: setup
		// starts over from the lowered coverage.
		if checkpointKey(id) != w.stream || w.readBack != nil {
			return errStreamReset
		}
		if err := w.reset(ctx, info, reasonRestored); err != nil {
			return err
		}
	} else if seen > w.lastSeen {
		if err := w.storeLastSeen(ctx, seen, seenAt); err != nil {
			return err
		}
	}
	if err := w.insertAndCheckpoint(ctx, rows); err != nil {
		return err
	}
	for _, msg := range messages {
		ackCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := msg.AckSync(nats.Context(ackCtx))
		cancel()
		if err != nil {
			return fmt.Errorf("acknowledge: %w", err)
		}
	}
	return nil
}
