package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// mark is one row of events.writer_marks (rule 3): a claim that every captured message of its
// key and filters, at or below through, in the stream history whose message at through is the one
// throughKey names, is in events.bus or inside a gap row of events.gaps. A mark is appended with
// quorum and never changed.
type mark struct {
	stream       string
	filters      string
	through      uint64
	throughKey   string
	created      time.Time
	seen         uint64
	seenKey      string
	canaries     []string
	prevCanaries []string
	writer       string
	at           time.Time
}

func (m mark) clone() mark {
	m.canaries, m.prevCanaries = slices.Clone(m.canaries), slices.Clone(m.prevCanaries)
	return m
}

// gapCanary names a gap row: its own stream key, which need not be the mark's, its range and
// its reason.
func gapCanary(g gapRow) string {
	return g.stream + "|" + strconv.FormatUint(g.first, 10) + "/" + strconv.FormatUint(g.last, 10) + "/" + g.reason
}

// parseGapCanary is the gap row a gap canary names; ok is false for a bus canary.
func parseGapCanary(canary string) (gapRow, bool) {
	stream, rest, found := strings.Cut(canary, "|")
	if !found {
		return gapRow{}, false
	}
	fields := strings.SplitN(rest, "/", 3)
	if len(fields) != 3 {
		return gapRow{}, false
	}
	first, err1 := strconv.ParseUint(fields[0], 10, 64)
	last, err2 := strconv.ParseUint(fields[1], 10, 64)
	if err1 != nil || err2 != nil {
		return gapRow{}, false
	}
	return gapRow{stream: stream, first: first, last: last, reason: fields[2]}, true
}

// splitCanaries parts canaries into events.bus message keys and gap canaries.
func splitCanaries(canaries []string) (busKeys, gapKeys []string) {
	for _, canary := range canaries {
		if _, ok := parseGapCanary(canary); ok {
			gapKeys = append(gapKeys, canary)
		} else {
			busKeys = append(busKeys, canary)
		}
	}
	return busKeys, gapKeys
}

// union is lists joined, each canary once, in first-seen order.
func union(lists ...[]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, list := range lists {
		for _, item := range list {
			if !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func marksQuery(name string) string {
	return "SELECT stream, filters, toString(through) AS through, through_key, toString(created) AS created, toString(seen) AS seen, seen_key, canaries, prev_canaries, writer, toString(at) AS at FROM events.writer_marks WHERE startsWith(stream, " + quote(name+"@") + ") FORMAT JSONEachRow"
}

// readMarks reads every mark of every key of the writer's stream name, of any writer.
func (w *writer) readMarks(ctx context.Context) ([]mark, error) {
	answer, err := w.ch.query(ctx, marksQuery(w.stream.name))
	if err != nil {
		return nil, fmt.Errorf("read marks: %w", err)
	}
	var marks []mark
	err = eachLine(answer, func(line []byte) error {
		var row struct {
			Stream       string   `json:"stream"`
			Filters      string   `json:"filters"`
			Through      uint64   `json:"through,string"`
			ThroughKey   string   `json:"through_key"`
			Created      string   `json:"created"`
			Seen         uint64   `json:"seen,string"`
			SeenKey      string   `json:"seen_key"`
			Canaries     []string `json:"canaries"`
			PrevCanaries []string `json:"prev_canaries"`
			Writer       string   `json:"writer"`
			At           string   `json:"at"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode mark: %w", err)
		}
		created, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.Created, time.UTC)
		if err != nil {
			return fmt.Errorf("decode mark's created: %w", err)
		}
		at, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.At, time.UTC)
		if err != nil {
			return fmt.Errorf("decode mark's at: %w", err)
		}
		marks = append(marks, mark{stream: row.Stream, filters: row.Filters, through: row.Through, throughKey: row.ThroughKey, created: created, seen: row.Seen, seenKey: row.SeenKey, canaries: row.Canaries, prevCanaries: row.PrevCanaries, writer: row.Writer, at: at})
		return nil
	})
	return marks, err
}

// appendMarks appends marks with quorum in one insert, each with this process's writer id and
// an at later than any it appended before, so no two of its marks share a sorting key. A mark is
// never inserted without quorum (rule 7).
func (w *writer) appendMarks(ctx context.Context, loop loopName, marks []mark, quorum int) error {
	for i := range marks {
		at := time.Now().UTC().Truncate(time.Millisecond)
		if !at.After(w.lastAt) {
			at = w.lastAt.Add(time.Millisecond)
		}
		w.lastAt = at
		marks[i].writer, marks[i].at = w.id, at
	}
	body, err := marksBody(marks)
	if err != nil {
		return err
	}
	w.hooks.onInsert(ctx, insertPoint{loop: loop, table: "writer_marks", rows: len(marks), quorum: quorum})
	return w.ch.insertQuorum(ctx, "writer_marks", body, quorum)
}

// appendMark appends m with quorum and returns it with the writer id and at it was appended with.
func (w *writer) appendMark(ctx context.Context, loop loopName, m mark, quorum int) (mark, error) {
	marks := []mark{m}
	err := w.appendMarks(ctx, loop, marks, quorum)
	return marks[0], err
}

// canaryLookups answers whether canaries are still in their tables, each read once: in
// events.bus by (the stream name, message_key), and in events.gaps by the gap canary's own
// stream key, range and reason.
type canaryLookups struct {
	w       *writer
	present map[string]bool
}

func (w *writer) newCanaryLookups() *canaryLookups {
	return &canaryLookups{w: w, present: map[string]bool{}}
}

// canaryChunk is the most keys one lookup names.
const canaryChunk = 512

// all reports whether every canary of lists is present.
func (c *canaryLookups) all(ctx context.Context, lists ...[]string) (bool, error) {
	canaries := union(lists...)
	if err := c.read(ctx, canaries); err != nil {
		return false, err
	}
	for _, canary := range canaries {
		if !c.present[canary] {
			return false, nil
		}
	}
	return true, nil
}

// read looks up each canary not read yet.
func (c *canaryLookups) read(ctx context.Context, canaries []string) error {
	var busKeys, gapKeys []string
	for _, canary := range canaries {
		if _, known := c.present[canary]; known {
			continue
		}
		if _, ok := parseGapCanary(canary); ok {
			gapKeys = append(gapKeys, canary)
		} else {
			busKeys = append(busKeys, canary)
		}
	}
	for chunk := range slices.Chunk(busKeys, canaryChunk) {
		if err := c.readBus(ctx, chunk); err != nil {
			return err
		}
	}
	for chunk := range slices.Chunk(gapKeys, canaryChunk) {
		if err := c.readGaps(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (c *canaryLookups) readBus(ctx context.Context, keys []string) error {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = quote(key)
	}
	answer, err := c.w.ch.query(ctx, "SELECT message_key FROM events.bus WHERE stream = "+quote(c.w.stream.name)+" AND message_key IN ("+strings.Join(quoted, ", ")+") FORMAT JSONEachRow")
	if err != nil {
		return fmt.Errorf("look up bus canaries: %w", err)
	}
	err = eachLine(answer, func(line []byte) error {
		var row struct {
			Key string `json:"message_key"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode bus canary: %w", err)
		}
		c.present[row.Key] = true
		return nil
	})
	c.absent(keys)
	return err
}

// absent records each of canaries that a lookup did not find.
func (c *canaryLookups) absent(canaries []string) {
	for _, canary := range canaries {
		if _, found := c.present[canary]; !found {
			c.present[canary] = false
		}
	}
}

func (c *canaryLookups) readGaps(ctx context.Context, canaries []string) error {
	tuples := make([]string, len(canaries))
	for i, canary := range canaries {
		g, _ := parseGapCanary(canary)
		tuples[i] = "(" + quote(g.stream) + ", " + strconv.FormatUint(g.first, 10) + ", " + strconv.FormatUint(g.last, 10) + ", " + quote(g.reason) + ")"
	}
	answer, err := c.w.ch.query(ctx, "SELECT stream, toString(first_seq) AS first_seq, toString(last_seq) AS last_seq, reason FROM events.gaps WHERE (stream, first_seq, last_seq, reason) IN ("+strings.Join(tuples, ", ")+") FORMAT JSONEachRow")
	if err != nil {
		return fmt.Errorf("look up gap canaries: %w", err)
	}
	err = eachLine(answer, func(line []byte) error {
		var row struct {
			Stream string `json:"stream"`
			First  uint64 `json:"first_seq,string"`
			Last   uint64 `json:"last_seq,string"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode gap canary: %w", err)
		}
		c.present[gapCanary(gapRow{stream: row.Stream, first: row.First, last: row.Last, reason: row.Reason})] = true
		return nil
	})
	c.absent(canaries)
	return err
}

// deletes reads the stream's deleted details at most once per step that asks for them: the
// stream check of a round or a tail round, a round's second info, or a setup.
type deletes struct {
	w    *writer
	info *streamInfo
}

// read is the stream's info with its deleted details.
func (d *deletes) read(ctx context.Context) (streamInfo, error) {
	if d.info == nil {
		info, err := d.w.stream.infoWithDeleted(ctx)
		if err != nil {
			return streamInfo{}, err
		}
		d.info = &info
	}
	return *d.info, nil
}

// deletedNotReplaced is step 2.3's test "deleted, not replaced": the deleted details name seq,
// the last sequence is not below it, and the stream's created time is created. A same-id restore
// changes created, so a delete after one reads as a restore.
func (d *deletes) deletedNotReplaced(ctx context.Context, seq uint64, created time.Time) (bool, error) {
	info, err := d.read(ctx)
	if err != nil {
		return false, err
	}
	return info.deleted[seq] && info.last >= seq && info.created.Equal(created), nil
}

// anchorHolds compares the stream's message at seq with the anchor held there, read under the
// created time created. It holds where the stream holds the same message, none where none was
// held, or a message deleted and not replaced, which deleted reports. Below the stream's first
// sequence nothing is compared.
func (w *writer) anchorHolds(ctx context.Context, seq uint64, anchor string, created time.Time, info streamInfo, d *deletes) (holds, deleted bool, err error) {
	if seq == 0 || seq < info.first {
		return true, false, nil
	}
	if info.last < seq {
		return false, false, nil
	}
	now, err := w.stream.keyAt(ctx, seq)
	switch {
	case err != nil:
		return false, false, err
	case now == anchor:
		return true, false, nil
	case now == "":
		deleted, err = d.deletedNotReplaced(ctx, seq, created)
		return deleted, deleted, err
	}
	return false, false, nil
}

// markAnchorHolds is rule 4's clause for a mark of the key NATS carries now, given the message
// key at its through (now, "" for none): a non-empty throughKey still names that message, or the
// message was deleted and not replaced under the mark's own created; an empty one means the
// stream holds no message there, its last sequence is not below it and its created is the mark's.
func markAnchorHolds(ctx context.Context, m mark, now string, info streamInfo, d *deletes) (bool, error) {
	if m.through == 0 || m.through < info.first {
		return true, nil
	}
	if m.throughKey == "" {
		return now == "" && info.last >= m.through && info.created.Equal(m.created), nil
	}
	if now == m.throughKey {
		return true, nil
	}
	if now != "" {
		return false, nil
	}
	return d.deletedNotReplaced(ctx, m.through, m.created)
}

// chooseMark is rule 5's start position: the highest valid mark (rule 4) of the key NATS carries
// now, of any writer, the newest by at on a tie. It walks the distinct through values from the
// highest down, one get each for the anchor, and stops at the first through holding a mark that
// passes every condition, so its answer does not depend on the order validity is tested in.
func (w *writer) chooseMark(ctx context.Context, info streamInfo, marks []mark, lookups *canaryLookups, d *deletes) (*mark, error) {
	byThrough := map[uint64][]mark{}
	for _, m := range marks {
		if m.stream == info.key {
			byThrough[m.through] = append(byThrough[m.through], m)
		}
	}
	for _, through := range slices.Backward(slices.Sorted(maps.Keys(byThrough))) {
		var now string
		if through > 0 && through >= info.first {
			var err error
			if now, err = w.stream.keyAt(ctx, through); err != nil {
				return nil, err
			}
		}
		var candidates []mark
		var canaries [][]string
		for _, m := range byThrough[through] {
			if m.filters != w.filterList {
				continue
			}
			holds, err := markAnchorHolds(ctx, m, now, info, d)
			if err != nil {
				return nil, err
			}
			if holds {
				candidates = append(candidates, m)
				canaries = append(canaries, m.canaries, m.prevCanaries)
			}
		}
		if err := lookups.read(ctx, union(canaries...)); err != nil {
			return nil, err
		}
		var chosen *mark
		for _, m := range candidates {
			valid, err := lookups.all(ctx, m.canaries, m.prevCanaries)
			if err != nil {
				return nil, err
			}
			if valid && (chosen == nil || m.at.After(chosen.at)) {
				chosen = &m
			}
		}
		if chosen != nil {
			return chosen, nil
		}
	}
	return nil, nil
}

// highestPresent is the highest through among marks of key whose canaries are all present, and
// whether there is one.
func highestPresent(ctx context.Context, key string, marks []mark, lookups *canaryLookups) (uint64, bool, error) {
	var mine []mark
	for _, m := range marks {
		if m.stream == key {
			mine = append(mine, m)
		}
	}
	slices.SortFunc(mine, func(a, b mark) int { return cmp.Compare(b.through, a.through) })
	for _, m := range mine {
		present, err := lookups.all(ctx, m.canaries, m.prevCanaries)
		if err != nil {
			return 0, false, err
		}
		if present {
			return m.through, true, nil
		}
	}
	return 0, false, nil
}

// errStoreRestored sends the writer back to setup: a canary of its newest mark is gone, so the
// store was restored.
var errStoreRestored = errors.New("a canary of the newest mark is missing from the store: the store was restored")
