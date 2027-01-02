package chains

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func answers(run OldRun) func(context.Context) (OldRun, error) {
	return func(context.Context) (OldRun, error) { return run, nil }
}

func (o *oldReader) Entry(ctx context.Context, mailbox stores.Identity, session string, seq uint64) (copies.Entry, Found, error) {
	run, err := o.Run(ctx, Question{Session: session, Mailbox: mailbox.Name, After: seq})
	switch {
	case run.Waits:
		return copies.Entry{}, NoAnswer, err
	case len(run.Entries) == 0:
		return copies.Entry{}, Nowhere, err
	}
	return run.Entries[0], Here, err
}

func (o *oldReader) Entries(ctx context.Context, mailbox stores.Identity, wanted []Wanted) ([]Reading, error) {
	read := make([]Reading, len(wanted))
	for i, each := range wanted {
		var err error
		if read[i].Entry, read[i].Found, err = o.Entry(ctx, mailbox, each.Session, each.Seq); err != nil {
			return nil, err
		}
	}
	return read, nil
}

const (
	lastOfAll = 300_000
	oldest    = lastOfAll - 100_000
)

func TestAQuestionSaysWhatTheReplicaSaw(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		last  uint64
		start Start
		plant func(*box)
		want  *Question
	}{
		{"an_old_copy", lastOfAll, Start{After: 100, Row: rowOf(100, 150_000, 290_000, 295_000)}, nil,
			&Question{After: 100, Listed: []uint64{295_000, 290_000, 150_000}, Whole: true, Old: 250_000, Last: lastOfAll}},
		{"an_old_copy_in_a_short_list", lastOfAll, Start{After: 100, Row: rowOf(101, 150_000, 290_000)}, nil,
			&Question{After: 100, Listed: []uint64{290_000, 150_000}, Old: 250_000, Last: lastOfAll}},
		{"the_first_old_number", lastOfAll, Start{After: 100, Row: rowOf(100, oldest-1)}, nil,
			&Question{After: 100, Listed: []uint64{oldest - 1}, Whole: true, Old: 250_000, Last: lastOfAll}},
		{"the_last_number_that_is_not_old", lastOfAll, Start{After: 100, Row: rowOf(100, oldest)}, func(b *box) { b.holds(oldest, 100) }, nil},
		{"with_reach_on_top", lastOfAll, Start{After: 100, Row: rowOf(100, 150_000), Reach: 299_000}, nil,
			&Question{After: 100, Listed: []uint64{299_000, 150_000}, Whole: true, Old: 250_000, Last: lastOfAll}},
		{"a_misfit", lastOfAll, Start{After: 100, Row: rowOf(100, 290_000)}, func(b *box) { b.holds(290_000, 280_000) },
			&Question{After: 100, Listed: []uint64{290_000}, Whole: true, Misfit: true, Old: 250_000, Last: lastOfAll}},
		{"a_short_list", lastOfAll, Start{After: 100, Row: rowOf(280_000, 290_000)}, func(b *box) { b.holds(290_000, 280_000) },
			&Question{After: 100, Listed: []uint64{290_000}, Old: 250_000, Last: lastOfAll}},
		{"all_that_the_page_has_no_room_for", lastOfAll, Start{After: 100, Row: rowOf(100, 290_000, 290_010, 290_020, 290_030), Copies: 1, Bytes: 1}, func(b *box) { b.holds(290_000, 280_000) },
			&Question{After: 100, Listed: []uint64{290_030, 290_020, 290_010, 290_000}, Whole: true, Misfit: true, Old: 250_000, Last: lastOfAll}},
		{"a_small_store", 40_000, Start{After: 100, Row: rowOf(100, 200)}, nil,
			&Question{After: 100, Listed: []uint64{200}, Whole: true, Misfit: true, Last: 40_000}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(row.last, native.FanoutLoss{})
				if row.plant != nil {
					row.plant(b)
				}
				run, asked := b.walks(row.start)
				if row.want == nil {
					require.Empty(t, asked)
					require.Equal(t, Complete, run.Stop)
					return
				}
				row.want.Session, row.want.Mailbox, row.want.RowAt = reader, mailNow, 77
				require.Equal(t, []Question{*row.want}, asked)
			})
		})
	}

	entries := []copies.Entry{{Seq: 150_000}, {Seq: 290_000}}
	lost := Lost{Gone: 149_000, Behind: 120_000, First: 110_000, Beside: []uint64{149_500}}
	nothing := Run{Stop: Waits, Why: ForOld, At: 150_000}
	for _, row := range []struct {
		name string
		says func(context.Context) (OldRun, error)
		want Run
	}{
		{"all_that_is_listed", answers(OldRun{Entries: append(entries[:2:2], copies.Entry{Seq: 295_000}), Lost: lost}),
			Run{Entries: append(entries[:2:2], copies.Entry{Seq: 295_000}), Lost: lost, Stop: Complete}},
		{"a_part_of_it", answers(OldRun{Entries: entries, Lost: lost}), Run{Entries: entries, Lost: lost, Stop: More}},
		{"only_a_loss", answers(OldRun{Lost: lost}), Run{Lost: lost, Stop: More}},
		{"only_a_loss_at_the_end", answers(OldRun{Lost: Lost{Gone: 295_000, First: 1}}), Run{Lost: Lost{Gone: 295_000, First: 1}, Stop: Complete}},
		{"the_last_one_stands_beside", answers(OldRun{Entries: entries, Lost: Lost{Beside: []uint64{295_000}}}),
			Run{Entries: entries, Lost: Lost{Beside: []uint64{295_000}}, Stop: Complete}},
		{"a_wait", answers(OldRun{Waits: true, Entries: entries, Lost: lost}), nothing},
		{"nothing_at_all", answers(OldRun{Lost: Lost{First: 110_000}}), nothing},
		{"an_error", func(context.Context) (OldRun, error) {
			return OldRun{Entries: entries, Lost: lost, WrongRow: true}, errors.New("no reader")
		}, nothing},
		{"no_word", func(ctx context.Context) (OldRun, error) { <-ctx.Done(); return OldRun{}, ctx.Err() }, nothing},
		{"a_wrong_row", answers(OldRun{Waits: true, WrongRow: true}), Run{Stop: Waits, Why: ForNewest, At: 150_000}},
	} {
		t.Run("the_answer_is_"+row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				began := time.Now()
				run := b.walksWith(&oldReader{says: row.says}, Start{After: 100, Row: rowOf(100, 150_000, 290_000, 295_000)})
				require.Equal(t, row.want, run)
				require.LessOrEqual(t, time.Since(began), 3*time.Second)
			})
		})
	}

	for name, row := range map[string]struct {
		ago   time.Duration
		why   Why
		asked int
		ends  time.Duration
	}{
		"a_second_before_the_end":     {5 * time.Second, ForReader, 1, time.Second},
		"six_seconds_after_the_begin": {6 * time.Second, ForTime, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				now := time.Now()
				old := &oldReader{says: func(ctx context.Context) (OldRun, error) { <-ctx.Done(); return OldRun{}, ctx.Err() }}
				run := b.walksWith(old, Start{After: 100, Row: rowOf(100, 150_000), Began: now.Add(-row.ago)})
				require.Equal(t, Run{Stop: Waits, Why: row.why, At: 150_000}, run)
				require.Len(t, old.asked, row.asked)
				require.Equal(t, row.ends, time.Since(now))
			})
		})
	}
}

func TestWithoutAReaderTheMailboxWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		row  native.FanoutRow
		at   uint64
		gets int
	}{
		{"old_copies", rowOf(100, 150_000), 150_000, 0},
		{"new_copies_behind_an_old_one", rowOf(100, 150_000, 290_000, 295_000), 150_000, 0},
		{"a_short_list", rowOf(280_000, 290_000, 295_000), 290_000, 1},
		{"a_misfit", rowOf(100, 290_000), 290_000, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				b.chain(100, 150_000, 290_000, 295_000)
				run := b.walksWith(nil, Start{After: 100, Row: row.row})
				require.Equal(t, Run{Stop: Waits, Why: ForOld, At: row.at}, run)
				require.Equal(t, row.gets, b.gets())
			})
		})
	}
}

func TestASingleGetSaysWhatStandsThere(t *testing.T) {
	t.Parallel()
	aged := copies.Entry{Seq: 150_000, Session: reader}
	for _, row := range []struct {
		name  string
		seq   uint64
		old   *oldReader
		plant func(*box)
		want  Found
		why   Why
		gets  int
	}{
		{"an_entry", 290_000, nil, func(*box) {}, Here, "", 1},
		{"an_entry_of_another_session", 290_000, nil, func(b *box) { b.holds(290_000, 0, ofAnother) }, Foreign, "", 1},
		{"a_message_that_is_no_entry", 290_000, nil, func(b *box) { v := b.values[290_000]; v.Subject = "mailbox.x"; b.values[290_000] = v }, Foreign, "", 1},
		{"a_header_that_cannot_be_read", 290_000, nil, func(b *box) { b.unreadable(290_000) }, NoAnswer, ForCopy, 1},
		{"a_broken_header", 290_000, nil, func(b *box) { b.hasHeader(290_000, "NATS/1.0\r\nName value\r\n\r\n") }, NoAnswer, ForCopy, 1},
		{"a_number_below_the_first_one", 149_999, &oldReader{}, func(*box) {}, Below, "", 0},
		{"nothing", 290_000, nil, func(b *box) { delete(b.values, 290_000) }, Absent, "", 20},
		{"no_answer", 290_000, nil, func(b *box) { b.says[290_000] = silent }, NoAnswer, ForCopy, 1},
		{"no_free_place", 290_000, nil, func(b *box) {
			b.says[290_000] = func(context.Context, int) error { return stores.ErrNoPlace }
		}, NoAnswer, ForTime, 1},
		{"an_old_entry_without_a_reader", 150_000, nil, func(*box) {}, NoAnswer, ForOld, 0},
		{"an_old_entry", 150_000, &oldReader{says: answers(OldRun{Entries: []copies.Entry{aged}})}, func(*box) {}, Here, "", 0},
		{"an_old_entry_of_which_the_reader_says_nothing", 150_000, &oldReader{says: func(ctx context.Context) (OldRun, error) {
			<-ctx.Done()
			return OldRun{Entries: []copies.Entry{aged}}, ctx.Err()
		}}, func(*box) {}, NoAnswer, ForOld, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				b.at.Info.State.FirstSeq = 150_000
				b.chain(150_000, 290_000)
				row.plant(b)
				w := &Walker{Clock: clock.Real()}
				if row.old != nil {
					w.Old = row.old
				}
				got := w.one(t.Context(), leader{at: b.at, read: b.read}, reader, row.seq)
				require.Equal(t, row.want, got.Found)
				require.Equal(t, row.why, got.Why)
				require.Equal(t, row.gets, b.gets())
				if row.want == Here {
					require.Equal(t, row.seq, got.Entry.Seq)
					if row.old != nil {
						require.Equal(t, []Question{{Session: reader, Mailbox: mailNow, After: row.seq}}, row.old.asked)
					}
				} else {
					require.Zero(t, got.Entry)
				}
				if row.want == Below {
					require.Empty(t, row.old.asked)
				}
			})
		})
	}
}

func TestACopyThatTheLeaderLacksIsAskedForAtTheReader(t *testing.T) {
	t.Parallel()
	const first = 150_000
	has := func(seq uint64) *oldReader {
		return &oldReader{says: answers(OldRun{Entries: []copies.Entry{{Seq: seq, Session: reader}}})}
	}
	for _, row := range []struct {
		name  string
		seq   uint64
		old   *oldReader
		want  Found
		why   Why
		asked int
		gets  int
	}{
		{"another_server_has_it", first - 1, has(first - 1), Here, "", 1, 0},
		{"no_server_has_it", first - 1, &oldReader{says: answers(OldRun{})}, Nowhere, "", 1, 0},
		{"one_server_is_silent", first - 1, &oldReader{}, NoAnswer, ForOld, 1, 0},
		{"the_reader_is_silent", first - 1, &oldReader{says: func(ctx context.Context) (OldRun, error) { <-ctx.Done(); return OldRun{}, ctx.Err() }}, NoAnswer, ForOld, 1, 0},
		{"without_a_reader", first - 1, nil, NoAnswer, ForOld, 0, 0},
		{"the_first_number_is_old", first, has(first), Here, "", 1, 0},
		{"a_new_one", 290_000, &oldReader{}, Here, "", 0, 1},
		{"another_server_has_a_new_one", 290_001, has(290_001), Here, "", 1, missTries},
		{"no_server_has_a_new_one", 290_001, &oldReader{says: answers(OldRun{})}, Nowhere, "", 1, missTries},
		{"one_server_is_silent_about_a_new_one", 290_001, &oldReader{}, NoAnswer, ForCopy, 1, missTries},
		{"a_new_one_without_a_reader", 290_001, nil, Absent, "", 0, missTries},
		{"another_server_can_read_it", 290_002, has(290_002), Here, "", 1, 1},
		{"one_server_is_silent_about_an_unreadable_one", 290_002, &oldReader{}, NoAnswer, ForCopy, 1, 1},
		{"another_replica_reads_what_the_leader_lacks", 290_001, &oldReader{says: func(context.Context) (OldRun, error) { return OldRun{}, ErrElsewhere }}, NoAnswer, ForOld, 1, missTries},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				b.at.Info.State.FirstSeq = first
				b.chain(first, 290_000, 290_002)
				b.unreadable(290_002)
				w := &Walker{Clock: clock.Real()}
				if row.old != nil {
					w.Old = row.old
				}
				got := w.late(t.Context(), leader{at: b.at, read: b.read}, reader, row.seq)
				require.Equal(t, row.want, got.Found)
				require.Equal(t, row.why, got.Why)
				if got.Found == Here {
					require.Equal(t, row.seq, got.Entry.Seq)
				} else {
					require.Zero(t, got.Entry)
				}
				require.Equal(t, row.gets, b.gets())
				if row.old != nil {
					require.Len(t, row.old.asked, row.asked)
				}
			})
		})
	}
}

func TestASingleReadThatTheCallCutShortWaitsForTime(t *testing.T) {
	t.Parallel()
	slow := &oldReader{says: func(ctx context.Context) (OldRun, error) { <-ctx.Done(); return OldRun{}, ctx.Err() }}
	for _, row := range []struct {
		name string
		seq  uint64
		had  time.Duration
		want Why
	}{
		{"the_leader_had_no_time", 290_000, silentAfter - time.Millisecond, ForTime},
		{"the_leader_had_its_time", 290_000, silentAfter, ForCopy},
		{"the_reader_was_not_asked", 150_000, 0, ForTime},
		{"the_reader_had_too_little_time", 150_000, oldWithin - time.Millisecond, ForReader},
		{"the_reader_had_its_time", 150_000, oldWithin + time.Millisecond, ForOld},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = identity(lastOfAll, native.FanoutLoss{})
				b.chain(150_000, 290_000)
				b.says[290_000] = silent
				ctx, cancel := context.WithTimeout(t.Context(), row.had)
				defer cancel()
				w := &Walker{Clock: clock.Real(), Old: slow}
				require.Equal(t, Single{Found: NoAnswer, Why: row.want}, w.one(ctx, leader{at: b.at, read: b.read}, reader, row.seq))
			})
		})
	}
}

func TestEachQuestionThatAnotherReplicaReadsIsSaid(t *testing.T) {
	t.Parallel()
	says, heard := ErrElsewhere, 0
	old := &oldReader{says: func(context.Context) (OldRun, error) { return OldRun{}, says }}
	w := &Walker{Clock: clock.Real(), Old: old, Elsewhere: func() { heard++ }}
	at := identity(lastOfAll, native.FanoutLoss{})
	asks := func() {
		w.ask(t.Context(), Question{Session: reader, Listed: []uint64{30}}, 30)
		w.fromOld(t.Context(), leader{at: at}, reader, 30)
		w.Entries(t.Context(), at, []Wanted{{Session: reader, Seq: 30}})
	}
	asks()
	require.Equal(t, 3, heard, "a run, one number and several")
	says = context.DeadlineExceeded
	asks()
	require.Equal(t, 3, heard, "the reader of this replica is silent")
	require.Len(t, old.asked, 6)
}
