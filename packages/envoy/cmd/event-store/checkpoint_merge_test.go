package main

import (
	"testing"
	"time"
)

// TestMergeCheckpoint enumerates setup's merge rule over the checkpoint the writer holds, the row of
// the replica it writes and the rows of the others: each of them absent, equal, below, tied at
// last_seen with another message's timestamp, or of another stream.
func TestMergeCheckpoint(t *testing.T) {
	const s, o = streamName + "@s", streamName + "@o"
	// seen1 and seen2 are the stream timestamps of two messages a restore put at the same sequence.
	seen1, seen2 := time.Unix(0, 1000).UTC(), time.Unix(0, 2000).UTC()
	row := func(stream string, covered, lastSeen uint64, seen time.Time, atMS int64) checkpointRow {
		return checkpointRow{Stream: stream, Covered: covered, LastSeen: lastSeen, LastSeenNS: seen.UnixNano(), AtMillis: atMS}
	}
	held := func(covered, lastSeen uint64, seen time.Time) heldCheckpoint {
		return heldCheckpoint{stream: s, covered: covered, lastSeen: lastSeen, lastSeenAt: seen, at: time.UnixMilli(300)}
	}
	type want struct {
		ok                bool
		stream            string
		covered, lastSeen uint64
		lastSeenAt        time.Time
		atMS              int64 // 0: no row of the written replica
		verify            uint64
		verifyAt          time.Time
		behind            bool
	}
	for _, c := range []struct {
		name    string
		held    heldCheckpoint
		current *checkpointRow
		others  []checkpointRow
		want    want
	}{
		{name: "nothing anywhere", want: want{}},
		{
			name: "start: the written replica's row alone", current: new(row(s, 3, 5, seen1, 100)),
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen1, atMS: 100},
		},
		{
			name: "start: another replica ahead", current: new(row(s, 3, 4, seen1, 100)), others: []checkpointRow{row(s, 5, 5, seen2, 200)},
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen2, atMS: 100, verify: 4, verifyAt: seen1, behind: true},
		},
		{
			name: "start: the written replica's older row ties with another timestamp", current: new(row(s, 2, 2, seen1, 100)), others: []checkpointRow{row(s, 2, 2, seen2, 200)},
			want: want{ok: true, stream: s, covered: 2, lastSeen: 2, lastSeenAt: seen2, atMS: 100, verify: 2, verifyAt: seen1},
		},
		{
			name: "start: the written replica's newer row ties with another timestamp", current: new(row(s, 2, 2, seen2, 200)), others: []checkpointRow{row(s, 2, 2, seen1, 100)},
			want: want{ok: true, stream: s, covered: 2, lastSeen: 2, lastSeenAt: seen2, atMS: 200},
		},
		{
			name: "start: the newest row names another stream", current: new(row(s, 5, 5, seen1, 100)), others: []checkpointRow{row(o, 1, 1, seen2, 200)},
			want: want{ok: true, stream: o, covered: 0, lastSeen: 1, lastSeenAt: seen2, atMS: 100, behind: true},
		},
		{
			name: "start: no row of the written replica", others: []checkpointRow{row(s, 4, 4, seen1, 200)},
			want: want{ok: true, stream: s, covered: 0, lastSeen: 4, lastSeenAt: seen1, behind: true},
		},
		{
			name: "held: equal to the written replica's row", held: held(5, 5, seen2), current: new(row(s, 5, 5, seen2, 300)),
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen2, atMS: 300},
		},
		{
			name: "held: the written replica's row below", held: held(5, 5, seen2), current: new(row(s, 3, 3, seen1, 100)),
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen2, atMS: 100, verify: 3, verifyAt: seen1, behind: true},
		},
		{
			name: "held: equal coverage, the written replica's row ties with another timestamp", held: held(5, 5, seen2), current: new(row(s, 5, 5, seen1, 100)),
			want: want{ok: true, stream: s, covered: 5, lastSeen: 5, lastSeenAt: seen2, atMS: 100, verify: 5, verifyAt: seen1},
		},
		{
			name: "held: coverage below the written replica's, which ties with another timestamp", held: held(4, 5, seen2), current: new(row(s, 5, 5, seen1, 100)),
			want: want{ok: true, stream: s, covered: 4, lastSeen: 5, lastSeenAt: seen2, atMS: 100, verify: 5, verifyAt: seen1},
		},
		{
			name: "held: coverage above the written replica's, which ties with another timestamp", held: held(5, 5, seen2), current: new(row(s, 3, 5, seen1, 100)),
			want: want{ok: true, stream: s, covered: 3, lastSeen: 5, lastSeenAt: seen2, atMS: 100, verify: 5, verifyAt: seen1},
		},
		{
			name: "held: coverage below the written replica's, same message at last_seen", held: held(4, 5, seen2), current: new(row(s, 5, 5, seen2, 100)),
			want: want{ok: true, stream: s, covered: 4, lastSeen: 5, lastSeenAt: seen2, atMS: 100},
		},
		{
			name: "held: a kept last_seen above every row", held: held(1, 2, seen2), current: new(row(s, 1, 1, seen1, 200)),
			want: want{ok: true, stream: s, covered: 1, lastSeen: 2, lastSeenAt: seen2, atMS: 200, verify: 1, verifyAt: seen1, behind: true},
		},
		{
			name: "held: no row of the written replica", held: held(4, 5, seen2),
			want: want{ok: true, stream: s, covered: 0, lastSeen: 5, lastSeenAt: seen2, behind: true},
		},
		{
			name: "held: the written replica's row names another stream", held: held(4, 5, seen2), current: new(row(o, 9, 9, seen1, 100)),
			want: want{ok: true, stream: s, covered: 0, lastSeen: 5, lastSeenAt: seen2, atMS: 100, behind: true},
		},
		{
			name: "held: another replica ahead", held: held(4, 4, seen1), current: new(row(s, 4, 4, seen1, 300)), others: []checkpointRow{row(s, 4, 6, seen2, 250)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 6, lastSeenAt: seen2, atMS: 300, verify: 4, verifyAt: seen1, behind: true},
		},
		{
			name: "held: another replica's row of another stream", held: held(4, 4, seen1), current: new(row(s, 4, 4, seen1, 300)), others: []checkpointRow{row(o, 9, 9, seen2, 400)},
			want: want{ok: true, stream: s, covered: 4, lastSeen: 4, lastSeenAt: seen1, atMS: 300},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var current checkpointRow
			if c.current != nil {
				current = *c.current
			}
			got, ok := mergeCheckpoint(c.held, current, c.current != nil, c.others)
			w := c.want
			if ok != w.ok {
				t.Fatalf("ok = %t, want %t", ok, w.ok)
			}
			if !ok {
				return
			}
			wantAt := time.Time{}
			if w.atMS != 0 {
				wantAt = time.UnixMilli(w.atMS)
			}
			if got.stream != w.stream || got.covered != w.covered || got.lastSeen != w.lastSeen || !got.lastSeenAt.Equal(w.lastSeenAt) || !got.at.Equal(wantAt) {
				t.Errorf("checkpoint %s %d/%d at %v, row time %v; want %s %d/%d at %v, row time %v",
					got.stream, got.covered, got.lastSeen, got.lastSeenAt, got.at, w.stream, w.covered, w.lastSeen, w.lastSeenAt, wantAt)
			}
			if got.verify != (w.verify != 0) || got.verifySeq != w.verify || !got.verifyAt.Equal(w.verifyAt) {
				t.Errorf("verify %t at %d, %v; want %t at %d, %v", got.verify, got.verifySeq, got.verifyAt, w.verify != 0, w.verify, w.verifyAt)
			}
			if got.behind != w.behind {
				t.Errorf("behind = %t, want %t", got.behind, w.behind)
			}
		})
	}
}
