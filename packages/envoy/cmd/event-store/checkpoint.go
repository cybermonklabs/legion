package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

var errStreamRecreated = errors.New("notification stream was recreated")

func streamIncarnation(info *nats.StreamInfo) string {
	return fmt.Sprintf("%s@%s#0", streamName, info.Config.Metadata[bus.StreamIDMetadataKey])
}

func parseIncarnation(incarnation string) (string, uint64, error) {
	value, ok := strings.CutPrefix(incarnation, streamName+"@")
	separator := strings.LastIndexByte(value, '#')
	if !ok || separator <= 0 {
		return "", 0, fmt.Errorf("invalid stream incarnation %q", incarnation)
	}
	epoch, err := strconv.ParseUint(value[separator+1:], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid stream incarnation %q: %w", incarnation, err)
	}
	return value[:separator], epoch, nil
}

func streamReset(info *nats.StreamInfo, incarnation string, lastSeen uint64) (bool, error) {
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return false, bus.ErrNoStreamID
	}
	previous, _, err := parseIncarnation(incarnation)
	if err != nil {
		return false, err
	}
	return id != previous || info.State.LastSeq < lastSeen, nil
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

func (c clickhouse) query(ctx context.Context, sql string) ([]byte, error) {
	endpoint, err := url.Parse(c.url)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewBufferString(sql))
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("clickhouse query: %s: %s", resp.Status, body)
	}
	return body, nil
}

func (w *writer) initializeCheckpoint(ctx context.Context) error {
	body, err := w.clickhouse.query(ctx, "SELECT stream,toString(covered_through) AS covered_through,toString(last_seen) AS last_seen,toString(toUnixTimestamp64Milli(at)) AS at_ms FROM events.writer_checkpoint FINAL WHERE startsWith(stream, '"+streamName+"@') ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow")
	if err != nil {
		return err
	}
	info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	if info.Config.Metadata[bus.StreamIDMetadataKey] == "" {
		return bus.ErrNoStreamID
	}
	current := streamIncarnation(info)
	if len(bytes.TrimSpace(body)) == 0 {
		if _, err := w.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.Context(ctx)); err == nil {
			return errors.New("consumer exists without a checkpoint")
		} else if !errors.Is(err, nats.ErrConsumerNotFound) {
			return err
		}
		w.incarnation = current
		if info.State.FirstSeq > 0 {
			w.covered = info.State.FirstSeq - 1
		}
		return w.storeCheckpoint(ctx, w.covered, info.State.LastSeq)
	}
	var row struct {
		Stream   string `json:"stream"`
		Covered  uint64 `json:"covered_through,string"`
		LastSeen uint64 `json:"last_seen,string"`
		AtMillis int64  `json:"at_ms,string"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &row); err != nil {
		return fmt.Errorf("decode checkpoint: %w", err)
	}
	w.incarnation, w.covered, w.lastSeen, w.checkpointAt = row.Stream, row.Covered, row.LastSeen, time.UnixMilli(row.AtMillis)
	previousID, _, err := parseIncarnation(w.incarnation)
	if err != nil {
		return err
	}
	currentID := info.Config.Metadata[bus.StreamIDMetadataKey]
	if currentID != previousID {
		if err := w.writeGap(ctx, w.incarnation, w.covered+1, w.lastSeen, "stream recreated; messages after last_seen unknown"); err != nil {
			return err
		}
		w.incarnation = current
		return w.storeCheckpoint(ctx, 0, info.State.LastSeq)
	}
	if info.State.LastSeq < w.lastSeen {
		return w.advanceEpoch(ctx, info.State.LastSeq)
	}
	return nil
}

func (w *writer) advanceEpoch(ctx context.Context, lastSeen uint64) error {
	id, epoch, err := parseIncarnation(w.incarnation)
	if err != nil {
		return err
	}
	if epoch == math.MaxUint64 {
		return errors.New("stream incarnation epoch exhausted")
	}
	if err := w.writeGap(ctx, w.incarnation, w.covered+1, w.lastSeen, "stream restored; messages after last_seen unknown"); err != nil {
		return err
	}
	previous := w.incarnation
	w.incarnation = fmt.Sprintf("%s@%s#%d", streamName, id, epoch+1)
	if err := w.storeCheckpoint(ctx, 0, lastSeen); err != nil {
		w.incarnation = previous
		return err
	}
	return nil
}

func (w *writer) storeCheckpoint(ctx context.Context, covered, lastSeen uint64) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	for !now.After(w.checkpointAt) {
		if !pause(ctx, time.Millisecond) {
			return ctx.Err()
		}
		now = time.Now().UTC().Truncate(time.Millisecond)
	}
	body, err := json.Marshal(struct {
		Stream  string `json:"stream"`
		Covered uint64 `json:"covered_through"`
		Last    uint64 `json:"last_seen"`
		At      string `json:"at"`
	}{w.incarnation, covered, lastSeen, now.Format("2006-01-02 15:04:05.000")})
	if err != nil {
		return err
	}
	body = append(body, '\n')
	token := fmt.Sprintf("checkpoint:%s:%d-%d", w.incarnation, covered, lastSeen)
	if err := w.clickhouse.insert(ctx, "writer_checkpoint", token, body); err != nil {
		return err
	}
	w.covered, w.lastSeen, w.checkpointAt = covered, lastSeen, now
	return nil
}

func (w *writer) writeGap(ctx context.Context, stream string, first, last uint64, reason string) error {
	body, err := json.Marshal(struct {
		Stream string `json:"stream"`
		First  uint64 `json:"first_seq"`
		Last   uint64 `json:"last_seq"`
		At     string `json:"found_at"`
		Reason string `json:"reason"`
	}{stream, first, last, time.Now().UTC().Format("2006-01-02 15:04:05.000"), reason})
	if err != nil {
		return err
	}
	body = append(body, '\n')
	return w.clickhouse.insert(ctx, "gaps", fmt.Sprintf("gap:%s:%d-%d:%s", stream, first, last, reason), body)
}

func (w *writer) checkCoverage(ctx context.Context) error {
	snapshot, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	if changed, err := streamReset(snapshot, w.incarnation, w.lastSeen); err != nil {
		return err
	} else if changed {
		return errStreamRecreated
	}
	if snapshot.State.LastSeq > w.lastSeen {
		if err := w.storeCheckpoint(ctx, w.covered, snapshot.State.LastSeq); err != nil {
			return err
		}
	}
	consumer, err := w.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.Context(ctx))
	if err != nil {
		return err
	}
	current, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return err
	}
	if changed, err := streamReset(current, w.incarnation, w.lastSeen); err != nil {
		return err
	} else if changed {
		return errStreamRecreated
	}
	first, last, next := checkpointDecision(w.covered, current.State.FirstSeq, snapshot.State.LastSeq, consumer.NumPending == 0 && consumer.NumAckPending == 0)
	if first != 0 {
		if err := w.writeGap(ctx, w.incarnation, first, last, "expired before covered; count unknown"); err != nil {
			return err
		}
	}
	if next > w.covered {
		return w.storeCheckpoint(ctx, next, w.lastSeen)
	}
	return nil
}
