package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

// markRow is a mark as a JSONEachRow answer writes it.
type markRow struct {
	Stream       string   `json:"stream"`
	Filters      string   `json:"filters"`
	Through      chUint   `json:"through"`
	ThroughKey   string   `json:"through_key"`
	Created      string   `json:"created"`
	Seen         chUint   `json:"seen"`
	SeenKey      string   `json:"seen_key"`
	Canaries     []string `json:"canaries"`
	PrevCanaries []string `json:"prev_canaries"`
	Writer       string   `json:"writer"`
	At           string   `json:"at"`
}

// decodeMarks reads the marks of a JSONEachRow answer of the mark columns.
func decodeMarks(answer []byte) ([]mark, error) {
	var marks []mark
	err := eachLine(answer, func(line []byte) error {
		var row markRow
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode mark: %w", err)
		}
		created, err := time.ParseInLocation(chTimeLayout, row.Created, time.UTC)
		if err != nil {
			return fmt.Errorf("decode mark's created: %w", err)
		}
		at, err := time.ParseInLocation(chTimeLayout, row.At, time.UTC)
		if err != nil {
			return fmt.Errorf("decode mark's at: %w", err)
		}
		marks = append(marks, mark{stream: row.Stream, filters: row.Filters, through: uint64(row.Through), throughKey: row.ThroughKey, created: created, seen: uint64(row.Seen), seenKey: row.SeenKey, canaries: row.Canaries, prevCanaries: row.PrevCanaries, writer: row.Writer, at: at})
		return nil
	})
	return marks, err
}

// readOneMark runs a read of at most one mark, and returns it or nil.
func (w *writer) readOneMark(ctx context.Context, statement string, params url.Values) (*mark, error) {
	answer, err := w.ch.query(ctx, statement, params)
	if err != nil {
		return nil, err
	}
	marks, err := decodeMarks(answer)
	if err != nil || len(marks) == 0 {
		return nil, err
	}
	return &marks[0], nil
}

// newestMark is key's newest mark by at, of any writer, or nil.
func (w *writer) newestMark(ctx context.Context, key string) (*mark, error) {
	m, err := w.readOneMark(ctx, newestMarkStatement, url.Values{"param_key": {paramText(key)}})
	if err != nil {
		return nil, fmt.Errorf("read the newest mark of %s: %w", key, err)
	}
	return m, nil
}

// highestSeenAfter is, of key's marks newer than at, the one of the highest seen, or nil.
func (w *writer) highestSeenAfter(ctx context.Context, key string, at time.Time) (*mark, error) {
	m, err := w.readOneMark(ctx, newerSeenStatement, url.Values{"param_key": {paramText(key)}, "param_at": {paramMillis(at)}})
	if err != nil {
		return nil, fmt.Errorf("read the marks of %s newer than %s: %w", key, paramMillis(at), err)
	}
	return m, nil
}

// keySeen is a key a mark of the writer's stream name names, and the highest seen of its marks
// with that row's anchor.
type keySeen struct {
	key     string
	seen    uint64
	seenKey string
}

// readKeys reads every key of the writer's stream name that a mark names, sorted.
func (w *writer) readKeys(ctx context.Context) ([]keySeen, error) {
	answer, err := w.ch.query(ctx, keysStatement, url.Values{"param_prefix": {paramText(w.stream.name + "@")}})
	if err != nil {
		return nil, fmt.Errorf("read the keys of %s's marks: %w", w.stream.name, err)
	}
	var keys []keySeen
	err = eachLine(answer, func(line []byte) error {
		var row struct {
			Stream  string `json:"stream"`
			Seen    chUint `json:"seen"`
			SeenKey string `json:"seen_key"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode a key of the marks: %w", err)
		}
		keys = append(keys, keySeen{key: row.Stream, seen: uint64(row.Seen), seenKey: row.SeenKey})
		return nil
	})
	slices.SortFunc(keys, func(a, b keySeen) int { return cmp.Compare(a.key, b.key) })
	return keys, err
}

// throughMarks is every mark of a key at one through.
type throughMarks struct {
	through uint64
	marks   []mark
}

// walk is rule 5's walk of key's marks: it calls visit with each page of the distinct through
// values, from the highest down, each with every mark at it, until visit stops it or the marks
// run out.
func (w *writer) walk(ctx context.Context, key string, visit func([]throughMarks) (bool, error)) error {
	statement, params := throughsStatement, url.Values{"param_key": {paramText(key)}}
	for {
		answer, err := w.ch.query(ctx, statement, params)
		if err != nil {
			return fmt.Errorf("walk the marks of %s: %w", key, err)
		}
		throughs, err := decodeThroughs(answer)
		if err != nil || len(throughs) == 0 {
			return err
		}
		page, err := w.marksAt(ctx, key, throughs)
		if err != nil {
			return err
		}
		w.hooks.onWalkPage(ctx, page)
		if stop, err := visit(page); stop || err != nil {
			return err
		}
		if len(throughs) < walkPage {
			return nil
		}
		statement = throughsBelowStatement
		params.Set("param_below", strconv.FormatUint(throughs[len(throughs)-1], 10))
	}
}

// decodeThroughs reads a page of the walk: one through a TabSeparated line, from the highest down.
func decodeThroughs(answer []byte) ([]uint64, error) {
	var throughs []uint64
	for line := range bytes.SplitSeq(answer, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		through, err := strconv.ParseUint(string(line), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("decode a page of the walk: %w", err)
		}
		throughs = append(throughs, through)
	}
	return throughs, nil
}

// marksAt reads every mark of key at throughs, grouped in throughs' order.
func (w *writer) marksAt(ctx context.Context, key string, throughs []uint64) ([]throughMarks, error) {
	byThrough := map[uint64][]mark{}
	for chunk := range slices.Chunk(throughs, lookupLimit) {
		answer, err := w.ch.query(ctx, marksAtStatement, url.Values{"param_key": {paramText(key)}, "param_throughs": {paramUints(chunk)}})
		if err != nil {
			return nil, fmt.Errorf("read the marks of %s at a page of the walk: %w", key, err)
		}
		marks, err := decodeMarks(answer)
		if err != nil {
			return nil, err
		}
		for _, m := range marks {
			byThrough[m.through] = append(byThrough[m.through], m)
		}
	}
	page := make([]throughMarks, len(throughs))
	for i, through := range throughs {
		page[i] = throughMarks{through: through, marks: byThrough[through]}
	}
	return page, nil
}

// flatten is every mark of page, from the highest through down.
func flatten(page []throughMarks) []mark {
	var marks []mark
	for _, at := range page {
		marks = append(marks, at.marks...)
	}
	return marks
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
	var unread []string
	for _, canary := range canaries {
		if _, known := c.present[canary]; !known {
			unread = append(unread, canary)
		}
	}
	busKeys, gapKeys := splitCanaries(unread)
	for chunk := range slices.Chunk(busKeys, lookupLimit) {
		if err := c.readBus(ctx, chunk); err != nil {
			return err
		}
	}
	for chunk := range slices.Chunk(gapKeys, lookupLimit) {
		if err := c.readGaps(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (c *canaryLookups) readBus(ctx context.Context, keys []string) error {
	answer, err := c.w.ch.query(ctx, busLookupStatement, url.Values{"param_name": {paramText(c.w.stream.name)}, "param_keys": {paramTexts(keys)}})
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
	rows := make([]gapRow, len(canaries))
	for i, canary := range canaries {
		rows[i], _ = parseGapCanary(canary)
	}
	answer, err := c.w.ch.query(ctx, gapLookupStatement, url.Values{"param_rows": {paramGapRows(rows)}})
	if err != nil {
		return fmt.Errorf("look up gap canaries: %w", err)
	}
	err = eachLine(answer, func(line []byte) error {
		var row struct {
			Stream string `json:"stream"`
			First  chUint `json:"first_seq"`
			Last   chUint `json:"last_seq"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode gap canary: %w", err)
		}
		c.present[gapCanary(gapRow{stream: row.Stream, first: uint64(row.First), last: uint64(row.Last), reason: row.Reason})] = true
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

// markFold is what setup reads from every mark of the key NATS carries now when none is valid,
// folded page by page: a key can hold millions of marks, and the walk holds one page at a time.
type markFold struct {
	// any: the key has a mark; ownFilters: one runs the writer's filters.
	any, ownFilters bool
	// present: a mark's canaries are all present, t being the highest through of such a mark.
	present bool
	t       uint64
	// seen is the highest seen of the marks, with its anchor and its mark's created.
	seen seenState
}

// chooseMark is rule 5's start position: the highest valid mark (rule 4) of the key NATS carries
// now, of any writer, the newest by at on a tie. It walks the distinct through values from the
// highest down, one get each for the anchor where a mark runs the writer's filters, and stops at
// the first through holding a mark that passes every condition, so its answer does not depend on
// the order validity is tested in. With no valid mark it returns the fold of every mark of the
// key, which setup's other rules read. Each page has its own canary lookups, so nothing of an
// earlier page is held.
func (w *writer) chooseMark(ctx context.Context, info streamInfo, d *deletes) (*mark, markFold, error) {
	var chosen *mark
	var fold markFold
	err := w.walk(ctx, info.key, func(page []throughMarks) (bool, error) {
		lookups := w.newCanaryLookups()
		for _, at := range page {
			var candidates []mark
			var canaries [][]string
			var now string
			read := false
			for _, m := range at.marks {
				fold.any = true
				if m.seen > fold.seen.seq {
					fold.seen = seenState{seq: m.seen, key: m.seenKey, created: m.created}
				}
				if m.filters != w.filterList {
					continue
				}
				fold.ownFilters = true
				if !read && at.through > 0 && at.through >= info.first {
					var err error
					if now, err = w.stream.keyAt(ctx, at.through); err != nil {
						return false, err
					}
				}
				read = true
				holds, err := markAnchorHolds(ctx, m, now, info, d)
				if err != nil {
					return false, err
				}
				if holds {
					candidates = append(candidates, m)
					canaries = append(canaries, m.canaries, m.prevCanaries)
				}
			}
			if err := lookups.read(ctx, union(canaries...)); err != nil {
				return false, err
			}
			for i, m := range candidates {
				valid, err := lookups.all(ctx, m.canaries, m.prevCanaries)
				if err != nil {
					return false, err
				}
				if valid && (chosen == nil || m.at.After(chosen.at)) {
					chosen = &candidates[i]
				}
			}
			if chosen != nil {
				return true, nil
			}
		}
		if !fold.present {
			t, present, err := highestPresent(ctx, flatten(page), lookups)
			if err != nil {
				return false, err
			}
			fold.t, fold.present = t, present
		}
		return false, nil
	})
	if err != nil || chosen != nil {
		return chosen, markFold{}, err
	}
	return nil, fold, nil
}

// highestPresent is the through of the first of marks, which run from the highest through down,
// whose canaries are all present, and whether there is one.
func highestPresent(ctx context.Context, marks []mark, lookups *canaryLookups) (uint64, bool, error) {
	for _, m := range marks {
		present, err := lookups.all(ctx, m.canaries, m.prevCanaries)
		if err != nil || present {
			return m.through, present, err
		}
	}
	return 0, false, nil
}

// presentThrough is "Another key"'s t for key: the highest through of its marks whose canaries
// are all present, 0 when it has none. Each page has its own canary lookups.
func (w *writer) presentThrough(ctx context.Context, key string) (uint64, error) {
	var t uint64
	err := w.walk(ctx, key, func(page []throughMarks) (bool, error) {
		through, found, err := highestPresent(ctx, flatten(page), w.newCanaryLookups())
		if found {
			t = through
		}
		return found, err
	})
	return t, err
}

// errStoreRestored sends the writer back to setup: a canary of its newest mark is gone, so the
// store was restored.
var errStoreRestored = errors.New("a canary of the newest mark is missing from the store: the store was restored")
