package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

const streamName = bus.Stream

type clickhouse struct {
	url, user, password string
	client              *http.Client
}

func (c clickhouse) insert(ctx context.Context, table, token string, body []byte) error {
	endpoint, err := url.Parse(c.url)
	if err != nil {
		return err
	}
	query := endpoint.Query()
	query.Set("query", "INSERT INTO events."+table+" FORMAT JSONEachRow")
	query.Set("wait_end_of_query", "1")
	if token != "" {
		query.Set("insert_deduplication_token", token)
	}
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("clickhouse insert %s: %s: %s", table, resp.Status, string(detail))
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

type writer struct {
	js           nats.JetStreamContext
	clickhouse   clickhouse
	covered      uint64
	incarnation  string
	lastSeen     uint64
	checkpointAt time.Time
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

type acknowledgementError struct{ cause error }

func (e *acknowledgementError) Error() string { return "acknowledge: " + e.cause.Error() }
func (e *acknowledgementError) Unwrap() error { return e.cause }

func (w *writer) batchHasConflict(ctx context.Context, messages []*nats.Msg, metadata []*nats.MsgMetadata) (bool, error) {
	first, last := metadata[0].Sequence.Stream, metadata[0].Sequence.Stream
	type storedRecord struct {
		hash          [sha256.Size]byte
		subject       string
		publishedMill int64
	}
	records := make(map[uint64]storedRecord, len(messages))
	var sequenceStorage [256 * 21]byte
	sequences := sequenceStorage[:0]
	for i, msg := range messages {
		seq := metadata[i].Sequence.Stream
		if i != 0 {
			sequences = append(sequences, ',')
		}
		sequences = strconv.AppendUint(sequences, seq, 10)
		if seq < first {
			first = seq
		}
		if seq > last {
			last = seq
		}
		records[seq] = storedRecord{hash: sha256.Sum256(msg.Data), subject: msg.Subject, publishedMill: metadata[i].Timestamp.UnixMilli()}
	}
	sql := fmt.Sprintf("SELECT toString(stream_seq) AS sequence,hex(SHA256(raw)) AS raw_hash,subject,toString(toUnixTimestamp64Milli(published_at)) AS published_ms FROM events.bus FINAL WHERE stream=unhex('%s') AND stream_seq BETWEEN %d AND %d AND stream_seq IN (%s) FORMAT JSONEachRow", hex.EncodeToString([]byte(w.incarnation)), first, last, sequences)
	body, err := w.clickhouse.query(ctx, sql)
	if err != nil {
		return false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	for {
		var row struct {
			Sequence    uint64 `json:"sequence,string"`
			Hash        string `json:"raw_hash"`
			Subject     string `json:"subject"`
			PublishedMS int64  `json:"published_ms,string"`
		}
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			return false, nil
		} else if err != nil {
			return false, fmt.Errorf("decode stored event records: %w", err)
		}
		expected, ok := records[row.Sequence]
		if ok && (!strings.EqualFold(row.Hash, hex.EncodeToString(expected.hash[:])) || row.Subject != expected.subject || row.PublishedMS != expected.publishedMill) {
			return true, nil
		}
	}
}

func (w *writer) insertAndAck(ctx context.Context, messages []*nats.Msg) error {
	if len(messages) == 0 {
		return nil
	}
	var metadataStorage [256]*nats.MsgMetadata
	metadata := metadataStorage[:0]
	for _, msg := range messages {
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		if meta.Stream != streamName {
			return fmt.Errorf("unexpected stream %q", meta.Stream)
		}
		metadata = append(metadata, meta)
	}
	conflict, err := w.batchHasConflict(ctx, messages, metadata)
	if err != nil {
		return err
	}
	if conflict {
		info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
		if err != nil {
			return err
		}
		id, _, err := parseIncarnation(w.incarnation)
		if err != nil {
			return err
		}
		if info.Config.Metadata[bus.StreamIDMetadataKey] != id {
			return errStreamRecreated
		}
		if err := w.advanceEpoch(ctx, info.State.LastSeq); err != nil {
			return err
		}
	}
	var body []byte
	var first, last uint64
	type chunk struct {
		start, end  int
		first, last uint64
	}
	var small [16]chunk
	chunks := small[:0]
	start := 0
	seen := w.lastSeen
	now := time.Now().UTC().Format("2006-01-02 15:04:05.000")
	for i, msg := range messages {
		meta := metadata[i]
		// The endpoint token identifies the contents only for a contiguous run.
		if i == 0 {
			first = meta.Sequence.Stream
		} else if meta.Sequence.Stream <= last || meta.Sequence.Stream-last != 1 {
			chunks = append(chunks, chunk{start, len(body), first, last})
			start = len(body)
			first = meta.Sequence.Stream
		}
		last = meta.Sequence.Stream
		if last > seen {
			seen = last
		}
		body = append(body, `{"stream":`...)
		body = appendJSONString(body, []byte(w.incarnation))
		body = append(body, `,"stream_seq":`...)
		body = strconv.AppendUint(body, meta.Sequence.Stream, 10)
		body = append(body, `,"subject":`...)
		body = appendJSONString(body, []byte(msg.Subject))
		body = append(body, `,"published_at":`...)
		body = appendJSONString(body, []byte(meta.Timestamp.UTC().Format("2006-01-02 15:04:05.000")))
		body = append(body, `,"written_at":`...)
		body = appendJSONString(body, []byte(now))
		body = append(body, `,"raw":`...)
		body = appendJSONString(body, msg.Data)
		body = append(body, '}', '\n')
	}
	chunks = append(chunks, chunk{start, len(body), first, last})
	if seen > w.lastSeen {
		if err := w.storeCheckpoint(ctx, w.covered, seen); err != nil {
			return err
		}
	}
	for _, part := range chunks {
		token := fmt.Sprintf("%s:%d-%d", w.incarnation, part.first, part.last)
		if err := w.clickhouse.insert(ctx, "bus", token, body[part.start:part.end]); err != nil {
			return err
		}
	}
	for _, msg := range messages {
		ackCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := msg.AckSync(nats.Context(ackCtx))
		cancel()
		if err != nil && !errors.Is(err, nats.ErrMsgAlreadyAckd) {
			return &acknowledgementError{cause: err}
		}
	}
	return nil
}
