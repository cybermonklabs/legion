package main

import (
	"slices"
	"testing"
	"time"
)

// TestMergeCheckpoint enumerates setup's merge rule over the checkpoint the writer holds, the
// serving replica's own row (absent, below, equal, tied at last_seen with another message's
// timestamp, above, of another stream) and the rows of other replica keys, wherever they were read
// (newer, older, higher and lower than the own row: each may set last_seen, none sets coverage),
// the start rule's choice of stream, and the closures of streams a recreation left behind.
func TestMergeCheckpoint(t *testing.T) {
	const s, o, d = streamName + "@s", streamName + "@o", streamName + "@d"
	// The serving replica is p; q is another replica key.
	const p, q = "p", "q"
	// seen1 and seen2 are the stream timestamps of two messages a restore put at the same sequence.
	seen1, seen2 := time.Unix(0, 1000).UTC(), time.Unix(0, 2000).UTC()
	row := func(stream, replica string, covered, lastSeen uint64, seen time.Time, atMS int64) coverageRow {
		return coverageRow{Stream: stream, Replica: replica, Covered: covered, LastSeen: lastSeen, LastSeenNS: seen.UnixNano(), AtMillis: atMS}
	}
	held := func(covered, lastSeen uint64, seen time.Time) heldCheckpoint {
		return heldCheckpoint{stream: s, covered: covered, lastSeen: lastSeen, lastSeenAt: seen, at: time.UnixMilli(300)}
	}
	type want struct {
		ok                bool
		stream            string
		covered, lastSeen uint64
		lastSeenAt        time.Time
		rollbackMS        int64 // the serving key's row at, 0 for none
		anchor            bool
		write             bool
		closures          []closure
	}
	for _, c := range []struct {
		name   string
		held   heldCheckpoint
		own    []coverageRow // read on the serving replica
		others []coverageRow // read on the other replicas
		want   want
	}{
		{name: "nothing anywhere", want: want{}},
		{
			name: "start: the own row alone", own: []coverageRow{row(s, p, 3, 5, seen1, 100)},
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen1, rollbackMS: 100},
		},
		{
			// The round-10 acceptance's case: q's row replicated to p ahead of p's bus rows.
			name: "start: another key's newer, higher row on the serving replica lends no coverage", own: []coverageRow{row(s, p, 2, 2, seen1, 100), row(s, q, 5, 5, seen2, 200)},
			want: want{ok: true, stream: s, covered: 2, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "start: another key's row and no own row", own: []coverageRow{row(s, q, 5, 5, seen2, 200)},
			want: want{ok: true, stream: s, covered: 0, lastSeen: 5, lastSeenAt: seen2, write: true},
		},
		{
			name: "start: another replica's row ahead", own: []coverageRow{row(s, p, 3, 4, seen1, 100)}, others: []coverageRow{row(s, q, 5, 5, seen2, 200)},
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "start: another key's older, lower row", own: []coverageRow{row(s, p, 5, 5, seen1, 300), row(s, q, 3, 3, seen1, 100)},
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen1, rollbackMS: 300},
		},
		{
			name: "start: the own row above every other row", own: []coverageRow{row(s, p, 4, 6, seen1, 100)}, others: []coverageRow{row(s, q, 5, 5, seen2, 200)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 6, lastSeenAt: seen1, rollbackMS: 100},
		},
		{
			name: "start: the own row's older tie with another timestamp", own: []coverageRow{row(s, p, 2, 2, seen1, 100)}, others: []coverageRow{row(s, q, 2, 2, seen2, 200)},
			want: want{ok: true, stream: s, covered: 2, lastSeen: 2, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "start: the own row's newer tie with another timestamp", own: []coverageRow{row(s, p, 2, 2, seen2, 200)}, others: []coverageRow{row(s, q, 2, 2, seen1, 100)},
			want: want{ok: true, stream: s, covered: 2, lastSeen: 2, lastSeenAt: seen2, rollbackMS: 200},
		},
		{
			// A closure raised a dead stream's row last; the stream NATS carries now is still named.
			name: "start: the stream NATS carries, named by an older row, over a newer row of a dead stream", own: []coverageRow{row(s, p, 5, 5, seen1, 100), row(d, p, 7, 7, seen2, 900)},
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen1, rollbackMS: 100},
		},
		{
			name: "start: no row names the stream NATS carries: the newest row's", own: []coverageRow{row(o, p, 5, 5, seen1, 100)}, others: []coverageRow{row(d, q, 1, 1, seen2, 200)},
			want: want{ok: true, stream: d, covered: 0, lastSeen: 1, lastSeenAt: seen2, write: true},
		},
		{
			name: "start: the own row names another stream", own: []coverageRow{row(o, p, 9, 9, seen1, 400)}, others: []coverageRow{row(s, q, 4, 4, seen2, 200)},
			want: want{ok: true, stream: s, covered: 0, lastSeen: 4, lastSeenAt: seen2, write: true},
		},
		{
			name: "held: equal to the own row", held: held(5, 5, seen2), own: []coverageRow{row(s, p, 5, 5, seen2, 300)},
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 300},
		},
		{
			name: "held: the own row below", held: held(5, 5, seen2), own: []coverageRow{row(s, p, 3, 3, seen1, 100)},
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "held: equal coverage, the own row tied with another timestamp", held: held(5, 5, seen2), own: []coverageRow{row(s, p, 5, 5, seen1, 100)},
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "held: coverage below the own row's, which ties with another timestamp", held: held(4, 5, seen2), own: []coverageRow{row(s, p, 5, 5, seen1, 100)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "held: coverage below the own row's, same message at last_seen", held: held(4, 5, seen2), own: []coverageRow{row(s, p, 5, 5, seen2, 100)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 5, lastSeenAt: seen2, rollbackMS: 100},
		},
		{
			name: "held: a kept last_seen above every row", held: held(1, 2, seen2), own: []coverageRow{row(s, p, 1, 1, seen1, 200)},
			want: want{ok: true, stream: s, covered: 1, lastSeen: 2, lastSeenAt: seen2, rollbackMS: 200, anchor: true, write: true},
		},
		{
			name: "held: no own row", held: held(4, 5, seen2), own: []coverageRow{row(s, q, 5, 5, seen2, 250)},
			want: want{ok: true, stream: s, covered: 0, lastSeen: 5, lastSeenAt: seen2, write: true},
		},
		{
			name: "held: the own row names another stream", held: held(4, 5, seen2), own: []coverageRow{row(o, p, 9, 9, seen1, 100)},
			want: want{ok: true, stream: s, covered: 0, lastSeen: 5, lastSeenAt: seen2, write: true},
		},
		{
			name: "held: another key's newer, higher row", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 300)}, others: []coverageRow{row(s, q, 6, 6, seen2, 350)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 6, lastSeenAt: seen2, rollbackMS: 300, anchor: true, write: true},
		},
		{
			name: "held: another key's older, lower row", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 300)}, others: []coverageRow{row(s, q, 2, 2, seen2, 150)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen1, rollbackMS: 300},
		},
		{
			name: "held: the own key's newer row read on another replica lends nothing", held: held(5, 5, seen1), own: []coverageRow{row(s, p, 3, 3, seen1, 100)}, others: []coverageRow{row(s, p, 5, 5, seen1, 280)},
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen1, rollbackMS: 100, anchor: true, write: true},
		},
		{
			name: "held: a tie with a row newer than the held checkpoint takes the row's timestamp", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 200)}, others: []coverageRow{row(s, q, 4, 4, seen2, 400)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen2, rollbackMS: 200, anchor: true, write: true},
		},
		{
			name: "closure: the serving key's row of a dead stream covers less than its highest last_seen", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 300), row(d, p, 3, 3, seen1, 100)}, others: []coverageRow{row(d, q, 3, 7, seen2, 150)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen1, rollbackMS: 300, closures: []closure{{row: row(d, p, 3, 3, seen1, 100), lastSeen: 7, lastSeenNS: seen2.UnixNano()}}},
		},
		{
			name: "closure: a dead stream's serving-key row already covers its highest last_seen", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 300), row(d, p, 7, 7, seen2, 100)}, others: []coverageRow{row(d, q, 3, 7, seen2, 150)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen1, rollbackMS: 300},
		},
		{
			name: "closure: no serving-key row of the dead stream", held: held(4, 4, seen1), own: []coverageRow{row(s, p, 4, 4, seen1, 300)}, others: []coverageRow{row(d, q, 3, 7, seen2, 150)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen1, rollbackMS: 300},
		},
		{
			// A writer that still holds a stream NATS replaced must not close the live one's rows.
			name: "closure: never of the stream NATS carries now", held: heldCheckpoint{stream: o, covered: 4, lastSeen: 4, lastSeenAt: seen1, at: time.UnixMilli(300)}, own: []coverageRow{row(o, p, 4, 4, seen1, 300), row(s, p, 2, 5, seen2, 350)},
			want: want{ok: true, stream: o, covered: 4, lastSeen: 4, lastSeenAt: seen1, rollbackMS: 300},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			all := append(slices.Clone(c.own), c.others...)
			got, ok := mergeCheckpoint(c.held, s, p, c.own, all)
			w := c.want
			if ok != w.ok {
				t.Fatalf("ok = %t, want %t", ok, w.ok)
			}
			if !ok {
				return
			}
			if got.stream != w.stream || got.covered != w.covered || got.lastSeen != w.lastSeen || !got.lastSeenAt.Equal(w.lastSeenAt) {
				t.Errorf("checkpoint %s %d/%d at %v; want %s %d/%d at %v", got.stream, got.covered, got.lastSeen, got.lastSeenAt, w.stream, w.covered, w.lastSeen, w.lastSeenAt)
			}
			if rollback := got.keys[p]; rollback.AtMillis != w.rollbackMS {
				t.Errorf("rollback time %d, want %d", rollback.AtMillis, w.rollbackMS)
			}
			if got.anchor != w.anchor || got.write != w.write {
				t.Errorf("anchor %t, write %t; want %t, %t", got.anchor, got.write, w.anchor, w.write)
			}
			if closed := closures(got.stream, s, p, all); !slices.Equal(closed, w.closures) {
				t.Errorf("closures %+v, want %+v", closed, w.closures)
			}
			for _, row := range all {
				if row.AtMillis > got.at.UnixMilli() {
					t.Errorf("the newest at %v is older than a row read at %d", got.at, row.AtMillis)
				}
			}
		})
	}
}
