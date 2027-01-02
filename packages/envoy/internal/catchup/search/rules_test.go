package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

type ends struct {
	messages   []uint64
	reached    uint64
	more       bool
	unreadable []Range
	expired    *Range
	withheld   []uint64
	hidden     []Hidden
	readers    int
	took       time.Duration
	err        error
}

func requireEnds(t testing.TB, w *world, q Question, want ends) {
	t.Helper()
	page, cleanup, err := w.searcher().Page(t.Context(), q)
	took := time.Since(w.began)
	require.NotNil(t, cleanup)
	if want.err != nil {
		require.ErrorIs(t, err, want.err)
		page.Texts = nil
		require.Zero(t, page)
		return
	}
	require.NoError(t, err)
	if want.messages == nil {
		want.messages = []uint64{}
	}
	got := ends{numbersOf(page), page.Reached, page.More, page.Unreadable, page.Expired, page.Withheld, page.Hidden, len(w.opened), took, nil}
	require.Equal(t, want, got)
	require.Equal(t, logNow, page.LogID)
	for _, m := range page.Messages {
		require.Equal(t, body(m.Seq), string(m.Data))
		require.Equal(t, w.subject(m.Seq), m.Subject)
	}
}

func TestHowAFirstPageEnds(t *testing.T) {
	for name, row := range map[string]struct {
		change func(w *world, q *Question)
		want   ends
	}{
		"every message that the leader counts came": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 1}},
		"the topic has no message": {func(w *world, q *Question) {
			w.topic, w.plays = nil, []play{{}}
		}, ends{reached: 20, readers: 1}},
		"the log is empty": {func(w *world, q *Question) {
			w.topic, w.plays, w.first, w.last = nil, []play{{}}, 0, 0
		}, ends{readers: 1}},
		"limit and there is more": {func(w *world, q *Question) {
			q.Limit, w.plays = 1, []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3}, reached: 3, more: true, readers: 1}},
		"limit and that was all": {func(w *world, q *Question) {
			q.Limit, w.plays = 2, []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3, 7}, reached: 7, more: true, readers: 1}},
		"limit and a hidden one is behind": {func(w *world, q *Question) {
			q.Limit, w.topic, w.plays = 2, all(3, 7, 12), []play{{steps: gives(3, 7, 12)}}
			q.JudgeText = judgingText(Closed, "a word", 12)
		}, ends{messages: []uint64{3, 7}, reached: 7, more: true, readers: 1}},
		"limit and the leader counts one more": {func(w *world, q *Question) {
			q.Limit, w.topic, w.plays = 2, all(3, 7, 12), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3, 7}, reached: 7, more: true, readers: 1}},
		"limit at the last entry and the leader counts one more": {func(w *world, q *Question) {
			q.Limit, w.topic, w.plays = 2, all(3, 7, 20), []play{{steps: gives(3, 20)}}
		}, ends{messages: []uint64{3, 20}, reached: 20, more: true, readers: 1}},
		"the bytes are full": {func(w *world, q *Question) {
			q.Bytes, w.plays = 1, []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3}, reached: 3, more: true, readers: 1}},
		"ten seconds are over": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{after: time.Second, seq: 3}, {after: time.Minute, seq: 7}}}}
		}, ends{messages: []uint64{3}, reached: 3, more: true, readers: 1, took: 10 * time.Second}},
		"a slow making is inside the ten seconds": {func(w *world, q *Question) {
			w.plays = []play{{makes: 4 * time.Second, steps: []step{{after: time.Second, seq: 3}, {after: time.Minute, seq: 7}}}}
		}, ends{messages: []uint64{3}, reached: 3, more: true, readers: 1, took: 10 * time.Second}},
		"one comes while the page listens": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 3}, {after: 2 * time.Second, seq: 7, hidden: true}}}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 1, took: 2 * time.Second}},
		"fewer came than the leader counts": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(3)}, {steps: gives(from(1, 20)...)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 2, took: 3 * time.Second}},
		"a damaged one shows without the filter": {func(w *world, q *Question) {
			w.damaged = all(7)
			w.plays = []play{{steps: gives(3)}, {steps: gives(from(1, 20, 7)...)}}
		}, ends{messages: []uint64{3}, reached: 20, unreadable: []Range{{7, 7}}, readers: 2, took: 4 * time.Second}},
		"fewer came and less than three seconds are left": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{after: time.Second, seq: 3}, {after: 7 * time.Second, seq: 7}}}}
			w.topic[12] = true
		}, ends{messages: []uint64{3, 7}, reached: 7, more: true, readers: 1, took: 11 * time.Second}},
		"nothing came in three seconds and the leader counts none": {func(w *world, q *Question) {
			w.topic, w.plays = nil, []play{{searching: true}}
		}, ends{reached: 20, readers: 1, took: 3 * time.Second}},
		"nothing came in three seconds and the leader counts some": {func(w *world, q *Question) {
			w.plays = []play{{searching: true}, {steps: gives(from(1, 20)...)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 2, took: 3 * time.Second}},
		"the reader without a filter still gets three seconds": {func(w *world, q *Question) {
			w.plays = []play{
				{makes: 4900 * time.Millisecond, searching: true},
				{makes: time.Second, steps: []step{{after: time.Second, seq: 1}, {after: time.Minute, seq: 2}}},
			}
		}, ends{reached: 1, more: true, readers: 2, took: 10900 * time.Millisecond}},
		"one stored after the count is left to the next page": {func(w *world, q *Question) {
			w.topic[25] = true
			w.plays = []play{{steps: gives(3, 7, 25)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 1}},
		"a newer message does not fill the count": {func(w *world, q *Question) {
			w.topic[25] = true
			w.plays = []play{{steps: gives(3, 25)}, {steps: gives(from(1, 20)...)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 2, took: 3 * time.Second}},
		"the leader names the numbers without an entry": {func(w *world, q *Question) {
			w.deleted, w.plays = all(5, 6, 20), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, unreadable: []Range{{5, 6}, {20, 20}}, readers: 1}},
		"a page that ends early names them up to its end": {func(w *world, q *Question) {
			q.Limit, w.deleted, w.plays = 1, all(2, 5), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3}, reached: 3, more: true, unreadable: []Range{{2, 2}}, readers: 1}},
		"more than a thousand numbers without an entry": {func(w *world, q *Question) {
			w.last, w.deleted = 1200, all(from(5, 1005)...)
			w.plays = []play{{steps: gives(append(from(1, 4), from(1006, 1200)...)...)}}
		}, ends{messages: []uint64{3}, reached: 104, more: true, unreadable: []Range{{5, 104}}, readers: 1, took: time.Second}},
		"the count jumps": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 3}, {seq: 7, count: 3}}}, {steps: gives(from(1, 20)...)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 2}},
		"the reader is lost": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 3}, {seq: 7, err: errors.New("409 Consumer Deleted")}}}, {steps: gives(from(1, 20)...)}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 2}},
		"nobody answers the first pull yet": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{err: nats.ErrNoResponders}, {seq: 3}, {seq: 7}}}}
		}, ends{messages: []uint64{3, 7}, reached: 20, readers: 1, took: pullAgain}},
		"a message is not for the caller": {func(w *world, q *Question) {
			q.Judge, w.plays = judging(Closed, 3), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{7}, reached: 20, withheld: []uint64{3}, readers: 1}},
		"a right cannot be read": {func(w *world, q *Question) {
			q.Judge, w.plays = judging(Unknown, 7), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3}, reached: 6, more: true, readers: 1}},
		"a right to a text cannot be read": {func(w *world, q *Question) {
			q.JudgeText, w.plays = judgingText(Unknown, "", 7), []play{{steps: gives(3, 7)}}
		}, ends{messages: []uint64{3}, reached: 6, more: true, readers: 1}},
		"the right to the first entry of the log cannot be read": {func(w *world, q *Question) {
			w.topic, q.Judge, w.plays = all(1), judging(Unknown, 1), []play{{steps: gives(1)}}
		}, ends{err: ErrNotMoved}},
		"the answer of the leader ends before the log did": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(3, 7)}}
			w.states = func(filter string) {
				if filter != "" {
					w.last = 6
				}
			}
		}, ends{err: bus.ErrStreamWentBack}},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				w := newWorld(t, 20, 3, 7)
				q := w.question(50)
				row.change(w, &q)
				requireEnds(t, w, q, row.want)
				if row.want.err == nil && len(w.deleted) <= missingMost {
					require.Equal(t, []string{wanted}, w.opened[0].filters)
				}
			})
		})
	}
}

func TestAFirstPageUsesPlainSearchForAPartialCount(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		w := newWorld(t, 20, 3, 7)
		w.subjectLimit = 1
		w.plays = []play{{steps: gives(3, 7)}, {steps: gives(from(1, 20)...)}}
		requireEnds(t, w, w.question(50), ends{messages: []uint64{3, 7}, reached: 20, readers: 2})
	})
}

func TestHowAPageBehindAPlaceEnds(t *testing.T) {
	for name, row := range map[string]struct {
		change func(w *world, q *Question)
		want   ends
	}{
		"the search came to the end of the log": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, readers: 1}},
		"an entry behind the end of the log is left to the next page": {func(w *world, q *Question) {
			w.topic[21], w.deleted = true, all(20)
			w.plays = []play{{steps: gives(from(5, 22, 20)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, unreadable: []Range{{20, 20}}, readers: 1, took: time.Second}},
		"the place is the end of the log": {func(w *world, q *Question) {
			q.After.Seq = 20
		}, ends{reached: 20}},
		"limit": {func(w *world, q *Question) {
			q.Limit, w.plays = 1, []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 7, more: true, readers: 1}},
		"the bytes are full": {func(w *world, q *Question) {
			q.Bytes, w.plays = 1, []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 7, more: true, readers: 1}},
		"ten seconds are over": {func(w *world, q *Question) {
			w.last = 900
			w.plays = []play{{steps: []step{{seq: 5}, {after: 4 * time.Second, seq: 6}, {after: 4 * time.Second, seq: 7}, {after: 4 * time.Second, seq: 8}}}}
		}, ends{messages: []uint64{7}, reached: 7, more: true, readers: 1, took: 10 * time.Second}},
		"no entry for five seconds and the leader has one": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(5, 6), searching: true}}
		}, ends{reached: 6, more: true, readers: 1, took: 5 * time.Second}},
		"no entry for five seconds and the leader has none": {func(w *world, q *Question) {
			w.damaged = all(20)
			w.plays = []play{{steps: gives(from(5, 19)...), searching: true}}
		}, ends{messages: []uint64{7, 12}, reached: 20, unreadable: []Range{{20, 20}}, readers: 1, took: 6 * time.Second}},
		"nothing waits and the leader has one": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(5, 6, 7)}}
		}, ends{messages: []uint64{7}, reached: 7, more: true, readers: 1}},
		"nothing waits and the leader has none": {func(w *world, q *Question) {
			w.deleted, w.damaged = all(19), all(20)
			w.plays = []play{{steps: gives(from(5, 18)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, unreadable: []Range{{19, 20}}, readers: 1, took: time.Second}},
		"the count jumps": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 5}, {seq: 6}, {seq: 8, count: 4}}}}
		}, ends{reached: 6, more: true, readers: 1}},
		"the reader begins anew": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 5}, {seq: 6}, {seq: 8, count: 1}}}}
		}, ends{reached: 6, more: true, readers: 1}},
		"the reader is lost": {func(w *world, q *Question) {
			w.plays = []play{{steps: []step{{seq: 5}, {seq: 6}, {err: errors.New("409 Consumer Deleted")}}}}
		}, ends{reached: 6, more: true, readers: 1}},
		"numbers are missing between two entries": {func(w *world, q *Question) {
			w.deleted, w.damaged = all(8), all(9)
			w.plays = []play{{steps: gives(from(5, 20, 8, 9)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, unreadable: []Range{{8, 9}}, readers: 1, took: time.Second}},
		"the server of the reader steps over a message that the leader has": {func(w *world, q *Question) {
			w.plays = []play{{steps: gives(from(5, 20, 12)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, readers: 1}},
		"the reads of the page itself are no silence": {func(w *world, q *Question) {
			w.last, w.slow[8], w.slow[9] = 900, 2*time.Second, 2*time.Second
			w.plays = []play{{steps: []step{{seq: 5}, {seq: 6}, {seq: 7}, {seq: 10}, {after: 3 * time.Second, seq: 11}, {after: 2500 * time.Millisecond, seq: 12}, {after: time.Minute, seq: 13}}}}
		}, ends{messages: []uint64{7, 12}, reached: 12, more: true, readers: 1, took: 10 * time.Second}},
		"more than a hundred numbers are missing": {func(w *world, q *Question) {
			w.last, w.topic, w.deleted = 200, all(5, 150), all(from(6, 140)...)
			w.plays = []play{{steps: gives(append([]uint64{5}, from(141, 200)...)...)}}
		}, ends{messages: []uint64{5}, reached: 105, more: true, unreadable: []Range{{6, 105}}, readers: 1, took: time.Second}},
		"the leader lacks an entry for a moment": {func(w *world, q *Question) {
			w.gets[12] = func(try int) error { w.damaged = map[uint64]bool{12: try == 1}; return nil }
			w.plays = []play{{steps: gives(from(5, 20, 12)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, readers: 1, took: time.Second}},
		"the leader does not say whether an entry is missing": {func(w *world, q *Question) {
			w.gets[9] = func(int) error { return nats.ErrTimeout }
			w.plays = []play{{steps: gives(from(5, 20, 9)...)}}
		}, ends{messages: []uint64{7}, reached: 8, more: true, readers: 1}},
		"the leader does not say it the second time": {func(w *world, q *Question) {
			w.deleted = all(9)
			w.gets[9] = func(try int) error {
				if try == 2 {
					return nats.ErrTimeout
				}
				return nil
			}
			w.plays = []play{{steps: gives(from(5, 20, 9)...)}}
		}, ends{messages: []uint64{7}, reached: 8, more: true, readers: 1, took: time.Second}},
		"nothing came and the leader has the next entries": {func(w *world, q *Question) {
			w.last = 300
			w.plays = []play{{searching: true}}
		}, ends{messages: []uint64{7, 12}, reached: 104, more: true, readers: 1, took: 5 * time.Second}},
		"nothing came and the leader has none either": {func(w *world, q *Question) {
			w.last, w.damaged = 300, all(from(5, 300)...)
			w.plays = []play{{searching: true}}
		}, ends{reached: 104, more: true, unreadable: []Range{{5, 104}}, readers: 1, took: 6 * time.Second}},
		"a text does not come": {func(w *world, q *Question) {
			w.slow[12] = time.Minute
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 11, more: true, readers: 1, took: readWithin}},
		"another message stands at the number": {func(w *world, q *Question) {
			w.gets[7] = func(int) error { delete(w.topic, 7); return nil }
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{reached: 6, more: true, readers: 1}},
		"a text that the leader cannot read": {func(w *world, q *Question) {
			w.damaged = all(7)
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 20, unreadable: []Range{{7, 7}}, readers: 1, took: time.Second}},
		"more than a hundred texts that the leader cannot read": {func(w *world, q *Question) {
			w.last, w.topic, w.damaged = 200, all(from(5, 150)...), all(from(5, 150)...)
			w.plays = []play{{steps: gives(from(5, 200)...)}}
		}, ends{reached: 104, more: true, unreadable: []Range{{5, 104}}, readers: 1, took: time.Second}},
		"a text that comes late takes its place before a later one": {func(w *world, q *Question) {
			q.Limit, w.gets[7] = 1, func(try int) error { w.damaged = map[uint64]bool{7: try == 1}; return nil }
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 11, more: true, readers: 1, took: time.Second}},
		"a hidden text that comes late takes no place": {func(w *world, q *Question) {
			q.Limit, w.gets[7] = 1, func(try int) error { w.damaged = map[uint64]bool{7: try == 1}; return nil }
			q.JudgeText = judgingText(Closed, "a word", 7)
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 12, more: true, hidden: []Hidden{{7, "a word"}}, readers: 1, took: time.Second}},
		"a right to a text cannot be read": {func(w *world, q *Question) {
			q.JudgeText = judgingText(Unknown, "", 12)
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 11, more: true, readers: 1}},
		"a message is not for the caller": {func(w *world, q *Question) {
			q.Judge = judging(Closed, 7)
			w.gets[7] = func(int) error { t.Error("the page read a text that is not for the caller"); return nil }
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 20, withheld: []uint64{7}, readers: 1}},
		"a right cannot be read": {func(w *world, q *Question) {
			q.Judge = judging(Unknown, 12)
			w.plays = []play{{steps: gives(from(5, 20)...)}}
		}, ends{messages: []uint64{7}, reached: 11, more: true, readers: 1}},
		"the right to the first entry cannot be read": {func(w *world, q *Question) {
			q.After.Seq, q.Judge = 6, judging(Unknown, 7)
			w.plays = []play{{steps: gives(from(7, 20)...)}}
		}, ends{err: ErrNotMoved}},
		"messages behind the place have expired": {func(w *world, q *Question) {
			w.first = 10
			w.plays = []play{{steps: gives(from(10, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 20, expired: &Range{5, 9}, readers: 1}},
		"the place is the beginning of a log whose first messages have expired": {func(w *world, q *Question) {
			q.After.Seq, w.first = 0, 10
			w.plays = []play{{steps: gives(from(10, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 20, expired: &Range{1, 9}, readers: 1}},
		"messages expire while the page begins": {func(w *world, q *Question) {
			w.plays = []play{{opens: func() { w.first = 8 }, steps: gives(from(8, 20)...)}}
		}, ends{messages: []uint64{12}, reached: 20, expired: &Range{5, 7}, readers: 1, took: time.Second}},
		"the log is another one than that of the place": {func(w *world, q *Question) {
			q.After.LogID = "log-a.0"
		}, ends{}},
		"the log becomes another one": {func(w *world, q *Question) {
			w.plays = []play{{opens: func() { w.name = "log-b.1" }, steps: gives(from(5, 20)...)}}
		}, ends{err: bus.ErrStreamIdentityChanged}},
		"the log goes back": {func(w *world, q *Question) {
			w.plays = []play{{opens: func() { w.last = 19 }, steps: gives(from(5, 20)...)}}
		}, ends{err: bus.ErrStreamWentBack}},
		"the log ends before the place": {func(w *world, q *Question) {
			q.After.Seq = 21
		}, ends{err: bus.ErrStreamWentBack}},
		"since a time": {func(w *world, q *Question) {
			q.After, q.Since = nil, storedAt(7)
			w.plays = []play{{steps: gives(from(7, 20)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, readers: 1}},
		"since a time and the entry before it is missing": {func(w *world, q *Question) {
			q.After, q.Since, w.damaged = nil, storedAt(5), all(5, 6)
			w.plays = []play{{steps: gives(from(7, 20)...)}}
		}, ends{messages: []uint64{7, 12}, reached: 20, unreadable: []Range{{5, 6}}, readers: 1, took: time.Second}},
		"since a time after the last entry of the log": {func(w *world, q *Question) {
			q.After, q.Since = nil, storedAt(21)
		}, ends{reached: 20}},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				w := newWorld(t, 20, 3, 7, 12)
				q := w.question(50)
				q.After = &Place{LogID: logNow, Seq: 4}
				row.change(w, &q)
				if q.After != nil && q.After.LogID != logNow {
					page, _, err := w.searcher().Page(t.Context(), q)
					require.NoError(t, err)
					require.Equal(t, Page{LogID: logNow, OtherLog: true}, page)
					return
				}
				requireEnds(t, w, q, row.want)
				for _, made := range w.opened {
					require.Empty(t, made.filters)
				}
			})
		})
	}
}

func TestAFirstPageCountsEachFilterApart(t *testing.T) {
	const a, b = "notifications.t.a.>", "notifications.t.b.>"
	for name, row := range map[string]struct {
		change func(w *world)
		want   ends
	}{
		"every message of both came": {func(w *world) {
			w.last, w.second = 9, all(5)
			w.plays = []play{{steps: gives(1, 2, 3, 4, 5)}}
		}, ends{messages: []uint64{1, 2, 3, 4, 5}, reached: 9, readers: 1}},
		"one of the second filter is missing": {func(w *world) {
			w.last, w.second = 9, all(5)
			w.plays = []play{{steps: gives(1, 2, 3, 4)}, {steps: gives(from(1, 9)...)}}
		}, ends{messages: []uint64{1, 2, 3, 4, 5}, reached: 9, readers: 2, took: 3 * time.Second}},
		"a newer message of the first filter comes between the two counts": {func(w *world) {
			w.states = func(filter string) {
				if filter == b {
					w.last = 4
				}
			}
			w.plays = []play{{steps: []step{{seq: 1}, {seq: 3}, {after: time.Second, seq: 4, hidden: true}}}, {steps: gives(from(1, 4)...)}}
		}, ends{messages: []uint64{1, 2, 3, 4}, reached: 4, readers: 2, took: 3 * time.Second}},
		"the page reaches as far as the shorter of the two answers": {func(w *world) {
			w.states = func(filter string) {
				if filter == b {
					w.last, w.second = 5, all(5)
				}
			}
			w.plays = []play{{steps: []step{{seq: 1}, {seq: 2}, {seq: 3}, {after: time.Second, seq: 5, hidden: true}}}}
			w.topic = all(1, 2, 3)
		}, ends{messages: []uint64{1, 2, 3}, reached: 3, readers: 1, took: time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				w := newWorld(t, 3, 1, 2, 3, 4)
				row.change(w)
				page, _, err := w.searcher().filtered(t.Context(), w.question(50), a, b)
				require.NoError(t, err)
				require.Equal(t, row.want, ends{numbersOf(page), page.Reached, page.More, page.Unreadable, page.Expired, page.Withheld, page.Hidden, len(w.opened), time.Since(w.began), nil})
				require.Equal(t, []string{a, b}, w.opened[0].filters)
			})
		})
	}
}

func TestAPageEndsWithinFifteenSeconds(t *testing.T) {
	for name, row := range map[string]struct {
		slow     []time.Duration
		messages []uint64
		took     time.Duration
	}{
		"the page asks for no text a second after the search": {
			[]time.Duration{700 * time.Millisecond, 700 * time.Millisecond, 700 * time.Millisecond}, []uint64{5, 6}, 11300 * time.Millisecond,
		},
		"the last text does not come in time": {[]time.Duration{time.Second, 2500 * time.Millisecond}, []uint64{5}, 13 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				w := newWorld(t, 900, from(5, 60)...)
				for i, slow := range row.slow {
					w.slow[5+uint64(i)] = slow
				}
				w.plays = []play{{makes: 4900 * time.Millisecond, steps: append(gives(from(5, 60)...), step{after: 4 * time.Second, seq: 61}, step{after: time.Hour, seq: 62})}}
				q := w.question(100)
				q.After = &Place{LogID: logNow, Seq: 4}
				requireEnds(t, w, q, ends{messages: row.messages, reached: row.messages[len(row.messages)-1], more: true, readers: 1, took: row.took})
			})
		})
	}
}

func TestTwoPagesReadOneTextAtATime(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		w := newWorld(t, 20, 7, 12)
		for _, seq := range []uint64{7, 12} {
			w.slow[seq] = time.Second
		}
		w.plays = []play{{steps: gives(from(5, 20)...)}, {steps: gives(from(5, 20)...)}}
		s, q := w.searcher(), w.question(50)
		q.After = &Place{LogID: logNow, Seq: 4}
		done := make(chan Page)
		for range 2 {
			go func() {
				page, _, err := s.Page(t.Context(), q)
				if err != nil {
					t.Error(err)
				}
				done <- page
			}()
		}
		for range 2 {
			require.Equal(t, []uint64{7, 12}, numbersOf(<-done))
		}
		require.Equal(t, 1, w.most)
		require.Equal(t, 4*time.Second, time.Since(w.began))
	})
}

func TestTheNamesOfTheReaders(t *testing.T) {
	refused := errors.New("no answer")
	t.Run("a name that is in use is passed over", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			w.taken["catchup-topic-1"], w.taken["catchup-topic-2"] = true, true
			w.plays = []play{{steps: gives(3)}}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.NoError(t, err)
			require.Equal(t, "catchup-topic-3", w.opened[0].name)
			require.Empty(t, w.removed)
			cleanup(t.Context())
			require.Equal(t, []string{"catchup-topic-3"}, w.removed)
		})
	})
	t.Run("all twelve are in use", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			for at := range 12 {
				w.taken[readerName(at)] = true
			}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.ErrorIs(t, err, ErrBusy)
			cleanup(t.Context())
			require.Empty(t, w.removed)
		})
	})
	t.Run("a page holds its name until its reader is gone", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			w.removes = func(try int) error {
				if try < 3 {
					return refused
				}
				return nil
			}
			w.plays = []play{{steps: gives(3)}, {steps: gives(3)}, {steps: gives(3)}}
			s := w.searcher()
			_, cleanup, err := s.Page(t.Context(), w.question(50))
			require.NoError(t, err)
			_, _, err = s.Page(t.Context(), w.question(50))
			require.NoError(t, err)
			cleanup(t.Context())
			require.Equal(t, 2*time.Second, time.Since(w.began))
			_, _, err = s.Page(t.Context(), w.question(50))
			require.NoError(t, err)
			require.Equal(t, []string{"catchup-topic-1", "catchup-topic-1", "catchup-topic-1"}, w.removed)
			require.Equal(t, []string{"catchup-topic-1", "catchup-topic-2", "catchup-topic-1"}, []string{w.opened[0].name, w.opened[1].name, w.opened[2].name})
		})
	})
	t.Run("a making without an answer is followed by a deletion", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			w.plays = []play{{makes: 6 * time.Second}}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.ErrorIs(t, err, context.DeadlineExceeded)
			cleanup(t.Context())
			require.Equal(t, []string{"catchup-topic-1"}, w.removed)
		})
	})
	t.Run("a reader that is gone already counts as deleted", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			w.removes = func(int) error { return jetstream.ErrConsumerNotFound }
			w.plays = []play{{steps: gives(3)}}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.NoError(t, err)
			cleanup(t.Context())
			require.Len(t, w.removed, 1)
		})
	})
	t.Run("the server lets a reader go after a minute", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3)
			w.removes = func(int) error { return refused }
			w.plays = []play{{steps: gives(3)}}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.NoError(t, err)
			cleanup(t.Context())
			require.Equal(t, time.Minute, time.Since(w.began))
		})
	})
	t.Run("the reader with the filter goes before the one without", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			w := newWorld(t, 20, 3, 7)
			w.plays = []play{{steps: gives(3)}, {steps: gives(from(1, 20)...)}}
			_, cleanup, err := w.searcher().Page(t.Context(), w.question(50))
			require.NoError(t, err)
			require.Equal(t, []string{"catchup-topic-1"}, w.removed)
			require.Equal(t, []opening{{0, "catchup-topic-1", 1, []string{wanted}}, {3 * time.Second, "catchup-topic-1", 1, nil}}, w.opened)
			cleanup(t.Context())
			require.Len(t, w.removed, 2)
		})
	})
}

func TestAPageThatEndsBeforeAMessage(t *testing.T) {
	page := Page{
		Messages: []Message{{Seq: 3}, {Seq: 7}, {Seq: 12}}, Reached: 20, Unreadable: []Range{{2, 2}, {5, 9}, {15, 15}},
		Expired: &Range{1, 1}, Withheld: []uint64{4, 8, 13}, Hidden: []Hidden{{6, "a"}, {9, "b"}}, Texts: []time.Duration{1, 2, 3},
	}
	require.Equal(t, Page{
		Messages: []Message{{Seq: 3}}, Reached: 6, More: true, Unreadable: []Range{{2, 2}, {5, 6}},
		Expired: &Range{1, 1}, Withheld: []uint64{4}, Hidden: []Hidden{{6, "a"}}, Texts: []time.Duration{1, 2, 3},
	}, page.Before(7))
	require.Equal(t, []Range{{2, 2}, {5, 9}, {15, 15}}, page.Unreadable)
	require.Equal(t, page, page.Before(21))
}
