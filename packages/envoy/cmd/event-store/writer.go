package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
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

// clickhouse sends each request to one replica and moves to the next one, in order, after any
// failure. The writer takes its coverage from the replica it writes, so a lagging replica cannot
// hand it coverage ahead of that replica's rows (readCheckpoint).
type clickhouse struct {
	urls           []string
	current        int
	user, password string
	client         *http.Client
}

// insert sends body to events.table with deduplication off. Every table's ReplacingMergeTree key
// collapses a repeated row: bus by message_key, gaps by range and reason, the checkpoint by stream.
// Deduplication adds nothing to that, and after a rollback Keeper can still hold the block of an
// insert the writer must make again, which it would then drop. On ClickHouse 26.8
// deduplicate_insert supersedes insert_deduplicate, which alone leaves deduplication on.
func (c *clickhouse) insert(ctx context.Context, table string, body []byte) error {
	params := url.Values{"query": {"INSERT INTO events." + table + " FORMAT JSONEachRow"}, "wait_end_of_query": {"1"}, "deduplicate_insert": {"disable"}}
	if _, err := c.post(ctx, params, body); err != nil {
		return fmt.Errorf("clickhouse insert %s: %w", table, err)
	}
	return nil
}

func (c *clickhouse) query(ctx context.Context, sql string) ([]byte, error) {
	body, err := c.post(ctx, nil, []byte(sql))
	if err != nil {
		return nil, fmt.Errorf("clickhouse query: %w", err)
	}
	return body, nil
}

func (c *clickhouse) post(ctx context.Context, params url.Values, body []byte) ([]byte, error) {
	answer, err := c.send(ctx, c.urls[c.current], params, body)
	if err != nil && len(c.urls) > 1 {
		failed := c.current
		c.current = (c.current + 1) % len(c.urls)
		slog.Warn("clickhouse replica failed; moving to the next", "failed_replica", failed, "next_replica", c.current, "error", err)
	}
	return answer, err
}

func (c *clickhouse) send(ctx context.Context, replica string, params url.Values, body []byte) ([]byte, error) {
	endpoint, err := url.Parse(replica)
	if err != nil {
		return nil, err
	}
	if params != nil {
		query := endpoint.Query()
		for name, values := range params {
			query[name] = values
		}
		endpoint.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s: %s", resp.Status, detail)
	}
	return io.ReadAll(resp.Body)
}

type writer struct {
	js     nats.JetStreamContext
	stored func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	// stream keys the checkpoint and the gaps: the stream name and its persistent id.
	stream       string
	clickhouse   clickhouse
	covered      uint64
	lastSeen     uint64
	lastSeenAt   time.Time
	checkpointAt time.Time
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

// insertAndCheckpoint inserts rows and then writes the checkpoint again. A backup taken after the
// newest checkpoint write and before this insert holds a checkpoint as new as the writer's; the
// write after the insert makes a restore of that backup show as older.
func (w *writer) insertAndCheckpoint(ctx context.Context, rows []busRow) error {
	if err := w.insertRows(ctx, rows); err != nil {
		return err
	}
	return w.storeCheckpoint(ctx, w.covered, w.lastSeen, w.lastSeenAt)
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
		if checkpointKey(id) != w.stream {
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
