package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// coverageRow is one row of events.writer_coverage, keyed by (stream, replica). It vouches for
// its replica only: that replica held, when the row was written, every captured message at or
// below Covered, or a gap row over it, in parts of events.bus and events.gaps whose blocks lie below
// its block bounds (one past the highest block each table held, 0 for none). LastSeen is a fact
// about the stream, which any row may carry.
type coverageRow struct {
	Stream     string `json:"stream"`
	Replica    string `json:"replica"`
	Covered    uint64 `json:"covered_through,string"`
	LastSeen   uint64 `json:"last_seen,string"`
	LastSeenNS int64  `json:"last_seen_ns,string"`
	BusBlock   uint64 `json:"bus_block,string"`
	GapsBlock  uint64 `json:"gaps_block,string"`
	AtMillis   int64  `json:"at_ms,string"`
}

func (r coverageRow) lastSeenAt() time.Time {
	return time.Unix(0, r.LastSeenNS).UTC()
}

// newer orders rows of one key by at, as ReplacingMergeTree(at) keeps the newest.
func (r coverageRow) newer(than coverageRow) bool {
	return r.AtMillis > than.AtMillis
}

// coverageKey is the key of a coverage row.
type coverageKey struct{ stream, replica string }

// wrote reports whether row is the last row this process wrote for its (stream, replica): one it
// only read, or one a process before it wrote, is not.
func (w *writer) wrote(row coverageRow) bool {
	last, ok := w.written[coverageKey{row.Stream, row.Replica}]
	return ok && last.AtMillis == row.AtMillis
}

const coverageColumns = "SELECT stream, replica, toString(covered_through) AS covered_through, toString(last_seen) AS last_seen, toString(toUnixTimestamp64Nano(last_seen_published_at)) AS last_seen_ns, toString(bus_block) AS bus_block, toString(gaps_block) AS gaps_block, toString(toUnixTimestamp64Milli(at)) AS at_ms FROM events.writer_coverage FINAL WHERE startsWith(stream, '" + streamName + "@')"

// coverageQuery reads every row, of every stream and every replica key.
const coverageQuery = coverageColumns + " FORMAT JSONEachRow"

// ownRowQuery reads the row of stream that replica holds of itself.
func ownRowQuery(stream, replica string) string {
	return coverageColumns + " AND stream = " + quote(stream) + " AND replica = " + quote(replica) + " FORMAT JSONEachRow"
}

func decodeCoverage(answer []byte) ([]coverageRow, error) {
	var rows []coverageRow
	err := eachLine(answer, func(line []byte) error {
		var row coverageRow
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode coverage: %w", err)
		}
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

// heldCheckpoint is the checkpoint the writer holds from before a failure: its stream (none at a
// start), coverage, last_seen with that message's stream timestamp, the newest at it read or
// wrote, and the newest row of each replica key of the stream it read or wrote.
type heldCheckpoint struct {
	stream     string
	covered    uint64
	lastSeen   uint64
	lastSeenAt time.Time
	at         time.Time
	keys       map[string]coverageRow
}

// closure is a stream other than the one setup works from and the one NATS carries now, whose
// serving-key row covers less than that stream's highest last_seen: a recreation's gap row may
// not have reached that replica. lastSeen and lastSeenNS are that highest last_seen and its stream
// timestamp.
type closure struct {
	row        coverageRow
	lastSeen   uint64
	lastSeenNS int64
}

// closures lists the closure of every stream but stream, the one setup works from, and current,
// the one NATS carries now, among all rows read.
func closures(stream, current, serving string, all []coverageRow) []closure {
	tops := map[string]coverageRow{}
	servingRows := map[string]coverageRow{}
	for _, row := range all {
		if row.Stream == stream || row.Stream == current {
			continue
		}
		if top, ok := tops[row.Stream]; !ok || row.LastSeen > top.LastSeen || row.LastSeen == top.LastSeen && row.newer(top) {
			tops[row.Stream] = row
		}
		if kept, ok := servingRows[row.Stream]; row.Replica == serving && (!ok || row.newer(kept)) {
			servingRows[row.Stream] = row
		}
	}
	var found []closure
	for _, stream := range slices.Sorted(maps.Keys(servingRows)) {
		if row, top := servingRows[stream], tops[stream]; row.Covered < top.LastSeen {
			found = append(found, closure{row: row, lastSeen: top.LastSeen, lastSeenNS: top.LastSeenNS})
		}
	}
	return found
}

// setupCheckpoint is the checkpoint setup works from and what it must still check or write.
type setupCheckpoint struct {
	heldCheckpoint
	// own is the serving replica's own row of the stream, read on that replica.
	own      coverageRow
	ownFound bool
	// anchor: own names another (last_seen, timestamp) pair than the one setup takes, below, tied
	// with another timestamp, or above. Setup reads the stream at own.LastSeen.
	anchor bool
	// write: the serving replica holds no own row of the stream, or one with another pair.
	write bool
}

// mergeCheckpoint is setup's merge of the checkpoint the writer holds, the serving replica's own
// row and every row of the stream on every replica that answered. current is the key of the stream
// NATS carries now; serving the serving replica's macro; own the rows read on the serving replica;
// all the rows read on every replica that answered, own among them. It reports false when no row
// and no held checkpoint name any stream.
//   - Stream: the held one; at a start, current when any row names it, else the newest row's.
//   - Coverage: the serving replica's own row of the stream, lowered by the held coverage; 0
//     without it. A row of another replica key lends no coverage, whatever its age.
//   - last_seen: the highest of the held checkpoint and every row of the stream, under every key;
//     the newer by at gives the timestamp on a tie.
//   - at: the newest at the writer holds or read, so each row it writes is its key's newest.
//   - keys: the newest row of each key of the stream; the serving key's as read on that replica.
func mergeCheckpoint(held heldCheckpoint, current, serving string, own, all []coverageRow) (setupCheckpoint, bool) {
	merged := setupCheckpoint{heldCheckpoint: held}
	seenAt := held.at.UnixMilli()
	if merged.stream == "" {
		var newest coverageRow
		for _, row := range all {
			if row.Stream == current {
				newest = row
				break
			}
			if !newest.newer(row) {
				newest = row
			}
		}
		if newest.Stream == "" {
			return setupCheckpoint{}, false
		}
		merged.heldCheckpoint, seenAt = heldCheckpoint{stream: newest.Stream, at: held.at}, 0
	}
	for _, row := range all {
		if row.AtMillis > merged.at.UnixMilli() {
			merged.at = time.UnixMilli(row.AtMillis)
		}
	}
	for _, row := range own {
		if row.Stream == merged.stream && row.Replica == serving {
			merged.own, merged.ownFound = row, true
		}
	}
	switch {
	case !merged.ownFound:
		merged.covered = 0
	case held.stream == "":
		merged.covered = merged.own.Covered
	default:
		merged.covered = min(held.covered, merged.own.Covered)
	}
	merged.keys = map[string]coverageRow{}
	if held.stream == merged.stream {
		maps.Copy(merged.keys, held.keys)
	}
	delete(merged.keys, serving)
	for _, row := range all {
		if row.Stream != merged.stream {
			continue
		}
		if row.LastSeen > merged.lastSeen || row.LastSeen == merged.lastSeen && row.AtMillis > seenAt {
			merged.lastSeen, merged.lastSeenAt, seenAt = row.LastSeen, row.lastSeenAt(), row.AtMillis
		}
		if kept, ok := merged.keys[row.Replica]; row.Replica != serving && (!ok || row.newer(kept)) {
			merged.keys[row.Replica] = row
		}
	}
	if merged.ownFound {
		merged.keys[serving] = merged.own
		merged.anchor = merged.own.LastSeen != merged.lastSeen || !merged.own.lastSeenAt().Equal(merged.lastSeenAt)
	}
	merged.write = !merged.ownFound || merged.anchor
	return merged, true
}

// readCoverage takes the checkpoint setup works from (mergeCheckpoint) out of the one the writer
// holds and the rows of the serving replica and of every other replica that answers within
// replicaWait, and holds it, with the closures those rows call for. current is the key of the stream
// NATS carries now.
func (w *writer) readCoverage(ctx context.Context, current string) (setupCheckpoint, []closure, bool, error) {
	answer, err := w.clickhouse.query(ctx, coverageQuery)
	if err != nil {
		return setupCheckpoint{}, nil, false, err
	}
	own, err := decodeCoverage(answer)
	if err != nil {
		return setupCheckpoint{}, nil, false, err
	}
	all := append(own, w.peerRows(ctx)...)
	held := heldCheckpoint{stream: w.stream, covered: w.covered, lastSeen: w.lastSeen, lastSeenAt: w.lastSeenAt, at: w.lastAt, keys: w.keys}
	merged, ok := mergeCheckpoint(held, current, w.clickhouse.serving(), own, all)
	w.stream, w.covered, w.lastSeen, w.lastSeenAt, w.lastAt, w.keys = merged.stream, merged.covered, merged.lastSeen, merged.lastSeenAt, merged.at, merged.keys
	if w.known == nil {
		w.known = map[string]bool{}
	}
	for _, row := range all {
		w.known[row.Replica] = true
	}
	return merged, closures(merged.stream, current, w.clickhouse.serving(), all), ok, nil
}

// peerRows reads every row each other replica holds, skipping one that does not answer within
// replicaWait. It moves the writer to no replica.
func (w *writer) peerRows(ctx context.Context) []coverageRow {
	var rows []coverageRow
	for i, address := range w.clickhouse.urls {
		if i == w.clickhouse.current || w.clickhouse.identity(i).macro == "" {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, replicaWait)
		answer, err := w.clickhouse.send(readCtx, i, nil, []byte(coverageQuery))
		cancel()
		var read []coverageRow
		if err == nil {
			read, err = decodeCoverage(answer)
		}
		if err != nil {
			w.clickhouse.forget(i, err)
			slog.Warn("clickhouse replica's coverage not read; setup goes on without it", "address", address, "error", err)
			continue
		}
		rows = append(rows, read...)
	}
	return rows
}

// checkStore refuses to go on when the serving replica holds no own row of the stream, or an older
// one than the newest the writer read there or wrote for it: a restore of the store, which no
// request of the writer's need see fail, took its rows back too. The writer's own coverage would
// cover what the store lost. Until the writer read or wrote that row there is nothing to compare.
func (w *writer) checkStore(ctx context.Context) error {
	held, ok := w.keys[w.clickhouse.serving()]
	if !ok {
		return nil
	}
	answer, err := w.clickhouse.query(ctx, ownRowQuery(w.stream, held.Replica))
	if err != nil {
		return err
	}
	rows, err := decodeCoverage(answer)
	if err != nil {
		return err
	}
	if len(rows) == 0 || held.newer(rows[0]) {
		return errStoreBehind
	}
	return nil
}

// insertCoverage writes rows through the serving replica in one insert, each with an at later than
// every at the writer read or wrote, so each is its key's newest; replication carries them to the
// replicas they name. Rows of the writer's stream become the rows it holds for their keys, and
// every row becomes the last this process wrote for its (stream, replica).
func (w *writer) insertCoverage(ctx context.Context, rows []coverageRow) error {
	if err := w.checkStore(ctx); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	for !now.After(w.lastAt) {
		if !pause(ctx, time.Millisecond) {
			return ctx.Err()
		}
		now = time.Now().UTC().Truncate(time.Millisecond)
	}
	var body []byte
	for i := range rows {
		rows[i].AtMillis = now.UnixMilli()
		line, err := json.Marshal(struct {
			Stream     string `json:"stream"`
			Replica    string `json:"replica"`
			Covered    uint64 `json:"covered_through"`
			LastSeen   uint64 `json:"last_seen"`
			LastSeenAt string `json:"last_seen_published_at"`
			BusBlock   uint64 `json:"bus_block"`
			GapsBlock  uint64 `json:"gaps_block"`
			At         string `json:"at"`
		}{rows[i].Stream, rows[i].Replica, rows[i].Covered, rows[i].LastSeen, rows[i].lastSeenAt().Format(publishedLayout), rows[i].BusBlock, rows[i].GapsBlock, now.Format(millisLayout)})
		if err != nil {
			return err
		}
		body = append(append(body, line...), '\n')
	}
	if err := w.clickhouse.insert(ctx, "writer_coverage", body); err != nil {
		return err
	}
	w.lastAt = now
	if w.keys == nil {
		w.keys = map[string]coverageRow{}
	}
	if w.written == nil {
		w.written = map[coverageKey]coverageRow{}
	}
	for _, row := range rows {
		if row.Stream == w.stream {
			w.keys[row.Replica] = row
		}
		w.written[coverageKey{row.Stream, row.Replica}] = row
	}
	return nil
}

// storeCoverage writes the serving replica's own row. A row that raises coverage, or the first own
// row, reads that replica's blocks; any other keeps the blocks of the own row it holds, which
// still bound the parts that row vouches for.
func (w *writer) storeCoverage(ctx context.Context, covered, lastSeen uint64, lastSeenAt time.Time) error {
	if lastSeenAt.IsZero() {
		lastSeenAt = time.Unix(0, 0)
	}
	row := coverageRow{Stream: w.stream, Replica: w.clickhouse.serving(), Covered: covered, LastSeen: lastSeen, LastSeenNS: lastSeenAt.UnixNano()}
	if held, ok := w.keys[row.Replica]; ok && covered <= w.covered {
		row.BusBlock, row.GapsBlock = held.BusBlock, held.GapsBlock
	} else {
		var err error
		if row.BusBlock, row.GapsBlock, err = w.clickhouse.blocks(ctx, w.clickhouse.current); err != nil {
			return err
		}
	}
	if err := w.insertCoverage(ctx, []coverageRow{row}); err != nil {
		return err
	}
	w.covered, w.lastSeen, w.lastSeenAt = covered, lastSeen, lastSeenAt.UTC()
	return nil
}

// syncPeers brings each other replica's row up to the serving replica's: once SYSTEM SYNC REPLICA
// of events.bus and events.gaps returned on that replica, it holds every part the serving replica
// committed before, and so the rows the serving replica's own row vouches for. A replica whose
// SYNC does not return keeps its row as it was.
func (w *writer) syncPeers(ctx context.Context) error {
	own, ok := w.keys[w.clickhouse.serving()]
	if !ok {
		return nil
	}
	var peers []int
	for i := range w.clickhouse.urls {
		if i == w.clickhouse.current {
			continue
		}
		if w.clickhouse.identity(i).macro == "" {
			idCtx, cancel := context.WithTimeout(ctx, replicaWait)
			err := w.clickhouse.identify(idCtx, i)
			cancel()
			if errors.As(err, new(configError)) {
				return err
			}
			if err != nil {
				continue
			}
		}
		if row, ok := w.keys[w.clickhouse.identity(i).macro]; ok && row.Covered == own.Covered && row.LastSeen == own.LastSeen && row.LastSeenNS == own.LastSeenNS {
			continue
		}
		peers = append(peers, i)
	}
	if len(peers) == 0 {
		return nil
	}
	rows := make([]*coverageRow, len(peers))
	failures := make([]error, len(peers))
	var wg sync.WaitGroup
	for n, i := range peers {
		wg.Go(func() {
			syncCtx, cancel := context.WithTimeout(ctx, 2*replicaWait)
			defer cancel()
			busErr, gapsErr := w.clickhouse.syncReplica(syncCtx, i)
			if failures[n] = errors.Join(busErr, gapsErr); failures[n] != nil {
				slog.Warn("clickhouse replica not synced; its coverage stays as it was", "address", w.clickhouse.urls[i], "error", failures[n])
				return
			}
			bus, gaps, err := w.clickhouse.blocks(syncCtx, i)
			if failures[n] = err; err != nil {
				slog.Warn("clickhouse replica's blocks not read; its coverage stays as it was", "address", w.clickhouse.urls[i], "error", err)
				return
			}
			rows[n] = &coverageRow{Stream: w.stream, Replica: w.clickhouse.identity(i).macro, Covered: own.Covered, LastSeen: own.LastSeen, LastSeenNS: own.LastSeenNS, BusBlock: bus, GapsBlock: gaps}
		})
	}
	wg.Wait()
	for n, i := range peers {
		w.clickhouse.forget(i, failures[n])
	}
	var write []coverageRow
	for _, row := range rows {
		if row != nil {
			write = append(write, *row)
		}
	}
	if len(write) == 0 {
		return nil
	}
	return w.insertCoverage(ctx, write)
}

// guard proves the serving replica's own row before setup trusts it. Once SYSTEM SYNC REPLICA of
// events.bus and events.gaps returned there, the replica holds every part it was to fetch, so the
// row stands, and synced is true. A SYNC that ran out of time (Code 159) leaves the replication
// queue readable: the row stands unless a part to fetch or attach starts below the row's block
// bound of its table, a part the replica held when the row was written and lost since (a clone
// detaches its parts, a broken part is removed), and then the replica's coverage is 0. Any other
// SYNC failure fails setup: a cloning replica is read-only (Code 242) and its queue reads empty.
func (w *writer) guard(ctx context.Context, own coverageRow, ownFound bool) (synced bool, err error) {
	busErr, gapsErr := w.clickhouse.syncReplica(ctx, w.clickhouse.current)
	if busErr == nil && gapsErr == nil {
		return true, nil
	}
	for _, err := range []error{busErr, gapsErr} {
		if err != nil && exceptionCode(err) != codeTimeoutExceeded {
			w.clickhouse.failed(err)
			return false, fmt.Errorf("sync replica: %w", err)
		}
	}
	queue, err := w.clickhouse.fetchQueue(ctx)
	if err != nil || !ownFound {
		return false, err
	}
	for _, part := range queue {
		first, err := part.firstBlock()
		if err != nil {
			return false, err
		}
		if part.Table == "bus" && first < own.BusBlock || part.Table == "gaps" && first < own.GapsBlock {
			slog.Warn("clickhouse replica is to fetch a part its coverage row vouched for; its coverage is 0", "replica", own.Replica, "table", part.Table, "part", part.Name)
			w.covered = 0
			return false, nil
		}
	}
	return false, nil
}

// closeStreams raises the serving replica's row of each stream a closure names to that stream's
// highest last_seen. A replica whose SYNC returned holds every gap row written before it; one whose
// SYNC did not may lack a recreation's gap, so it gets that gap first.
func (w *writer) closeStreams(ctx context.Context, closures []closure, synced bool) error {
	for _, c := range closures {
		if !synced {
			if err := w.writeGap(ctx, c.row.Stream, c.row.Covered+1, c.lastSeen, reasonRecreated); err != nil {
				return err
			}
		}
		bus, gaps, err := w.clickhouse.blocks(ctx, w.clickhouse.current)
		if err != nil {
			return err
		}
		raised := coverageRow{Stream: c.row.Stream, Replica: c.row.Replica, Covered: c.lastSeen, LastSeen: c.lastSeen, LastSeenNS: c.lastSeenNS, BusBlock: bus, GapsBlock: gaps}
		if err := w.insertCoverage(ctx, []coverageRow{raised}); err != nil {
			return err
		}
	}
	return nil
}
