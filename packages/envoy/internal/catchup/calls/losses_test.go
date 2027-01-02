package calls

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	lossSession = "ses_a"
	lossMailbox = "mail-a.22222222222222222222222222222222"
	lossNow     = int64(1_798_700_000_000)
)

func hoursAgo(hours int64) int64 { return lossNow - hours*time.Hour.Milliseconds() }

func linked(seq, before uint64) copies.Entry {
	return copies.Entry{Seq: seq, Session: lossSession, Header: native.CopyHeader{MailboxBefore: before, LogSeq: 10 * seq}, StoredAt: linkedAt(seq)}
}

func linkedAt(seq uint64) int64 { return hoursAgo(10) + int64(seq)*time.Minute.Milliseconds() }

func gapEntry(seq, before uint64) copies.Entry {
	entry := linked(seq, before)
	entry.Header.LogSeq, entry.Gap = 0, &native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: 1}
	return entry
}

func ofOld(gone, behind, first uint64, entries ...copies.Entry) chains.Run {
	return chains.Run{Entries: entries, Stop: chains.More, Lost: chains.Lost{Gone: gone, Behind: behind, First: first}}
}

func passesBy(run chains.Run, beside ...uint64) chains.Run {
	run.Beside = beside
	return run
}

func ofReplica(entries ...copies.Entry) chains.Run {
	return chains.Run{Entries: entries, Stop: chains.Complete}
}

func rowLists(before uint64, numbers ...uint64) mailrules.MailboxIndex {
	return mailrules.MailboxIndex{Numbers: numbers, Before: before, Newest: numbers[len(numbers)-1]}
}

func firstStored(at int64) bus.StreamInfo {
	return bus.StreamInfo{State: jetstream.StreamState{Msgs: 1, FirstSeq: 1, FirstTime: time.UnixMilli(at)}}
}

func asksSince(since int64, numbers ...uint64) (questions []mailrules.CopyQuestion) {
	for _, number := range numbers {
		questions = append(questions, mailrules.CopyQuestion{Seq: number, Since: since})
	}
	return questions
}

func lostUpTo(previous, last uint64, since int64) mailrules.MailboxLoss {
	return mailrules.MailboxLoss{
		Gap:      mailrules.Gap{Kind: "lost", Session: lossSession, MailboxID: lossMailbox, LastLost: last, Since: since},
		Previous: previous, LostThrough: last,
	}
}

func lostOpenly(previous, last uint64) mailrules.MailboxLoss {
	loss := lostUpTo(previous, last, hoursAgo(72))
	loss.Gap.OpenStart = true
	return loss
}

func lostAlone(seq uint64, since int64) mailrules.MailboxLoss { return lostUpTo(seq-1, seq, since) }

func judged(t *testing.T, f lossFacts, stands map[uint64]chains.Single) (lossVerdict, []uint64) {
	t.Helper()
	f.Session, f.MailboxID, f.Now, f.Read = lossSession, lossMailbox, lossNow, map[uint64]chains.Single{}
	var read []uint64
	for numbers := toRead(f); len(numbers) != 0; numbers = toRead(f) {
		for _, number := range numbers {
			require.NotContains(t, f.Read, number, "each entry is read once")
			got, answered := stands[number]
			if !answered {
				got.Found = chains.NoAnswer
			}
			f.Read[number] = got
			read = append(read, number)
		}
	}
	return lossesOf(f), read
}

func here(entry copies.Entry) chains.Single { return chains.Single{Entry: entry, Found: chains.Here} }

func TestALostNumberGoesByNumberAndAge(t *testing.T) {
	t.Parallel()
	const waits, waited = lossNow - 10*60_000 + 1, lossNow - 10*60_000
	young, old := firstStored(hoursAgo(71)+1), firstStored(hoursAgo(71))
	row := native.FanoutRow{Copy: 9, StoredAt: hoursAgo(71) * 1_000_000}
	youngRow := row
	youngRow.StoredAt += 1_000_000
	upToNine := rowLists(4, 6, 8, 9)
	for _, each := range []struct {
		name string
		f    lossFacts
		want lossVerdict
	}{
		{"nothing_is_gone", lossFacts{After: 7, Run: ofOld(0, 0, 1, linked(8, 7)), Store: young}, lossVerdict{}},

		{"no_server_was_asked", lossFacts{After: 5, Run: ofOld(8, 0, 1, linked(9, 8)), Index: upToNine, Store: old},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 8}, MustAsk: []uint64{6, 8}, Found: []lists.Case{ServerNotAsked}}},
		{"at_the_first_number", lossFacts{After: 5, Run: ofOld(8, 0, 8), Index: upToNine, Store: old},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 8}, MustAsk: []uint64{6, 8}, Found: []lists.Case{ServerNotAsked}}},
		{"it_waits_for_less_than_ten_minutes", lossFacts{Run: ofOld(8, 0, 1), Index: upToNine, MustAsk: asksSince(waits, 6, 8)},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 8}, MustAsk: []uint64{6, 8}, Found: []lists.Case{ServerNotAsked}}},
		{"another_number_waits_for_ten_minutes", lossFacts{Run: ofOld(8, 0, 1), Index: upToNine, MustAsk: asksSince(waited, 6)},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 8}, MustAsk: []uint64{6, 8}, Found: []lists.Case{ServerNotAsked}}},
		{"it_waits_for_ten_minutes", lossFacts{Run: ofOld(8, 0, 1), Index: upToNine, MustAsk: asksSince(waited, 6, 8)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, MustAsk: []uint64{6, 8}, Found: []lists.Case{CopyDamaged}}},
		{"numbers_that_the_answer_names", lossFacts{After: 5, Run: passesBy(ofOld(9, 6, 1), 8), Index: upToNine},
			lossVerdict{EndsBefore: 9, Held: holdup{chains.ForCopy, 9}, MustAsk: []uint64{9}, Found: []lists.Case{ServerNotAsked}}},

		{"the_first_message_is_old", lossFacts{Run: ofOld(8, 0, 9), Index: upToNine, Row: youngRow, Store: old},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, Expired: []uint64{6, 8}}},
		{"what_has_ended_is_asked_for_no_more", lossFacts{Run: ofOld(8, 0, 9), Index: upToNine, Store: old, MustAsk: asksSince(waits, 3, 6, 8, 9)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, Settled: []uint64{3, 6, 8}, Expired: []uint64{6, 8}}},
		{"the_newest_number_is_old", lossFacts{Run: ofOld(9, 0, 10), Index: upToNine, Row: row, Store: young},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 9)}, Expired: []uint64{6, 8, 9}}},
		{"the_newest_number_is_young", lossFacts{Run: ofOld(9, 0, 10), Index: upToNine, Row: youngRow, Store: young, MustAsk: asksSince(waited, 9)},
			lossVerdict{EndsBefore: 9, Held: holdup{forYoung, 9}, Found: []lists.Case{CopyTooYoung}}},
		{"nothing_shows_its_age", lossFacts{Run: ofOld(8, 0, 9), Index: upToNine, Row: row, Store: young},
			lossVerdict{EndsBefore: 8, Held: holdup{forYoung, 8}, MustAsk: []uint64{6, 8}, Found: []lists.Case{CopyTooYoung}}},
		{"nothing_shows_its_age_for_ten_minutes", lossFacts{Run: ofOld(8, 0, 9), Index: upToNine, Row: row, Store: young, MustAsk: asksSince(waited, 8)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, MustAsk: []uint64{6, 8}, Expired: []uint64{6, 8}}},
		{"behind_an_entry_that_stands", lossFacts{Run: ofOld(8, 6, 9), Index: upToNine, Store: old},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(6, 8)}, Expired: []uint64{8}}},

		{"no_server_has_any_of_them", lossFacts{Run: ofOld(8, 0, 1, linked(9, 8)), Index: upToNine, Store: old, Nowhere: []uint64{6, 8}},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, MustAsk: []uint64{}, Found: []lists.Case{CopyDamaged}}},
		{"one_is_still_open", lossFacts{Run: ofOld(8, 0, 1), Index: upToNine, Nowhere: []uint64{8}},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 6}, MustAsk: []uint64{6}, Found: []lists.Case{ServerNotAsked}}},
		{"the_open_one_waits_for_ten_minutes", lossFacts{Run: ofOld(8, 0, 1), Index: upToNine, Nowhere: []uint64{8}, MustAsk: asksSince(waited, 6)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, MustAsk: []uint64{6}, Found: []lists.Case{CopyDamaged}}},
		{"no_server_has_what_nothing_shows_the_age_of", lossFacts{Run: ofOld(8, 0, 9), Index: upToNine, Row: row, Store: young, Nowhere: []uint64{6, 8}},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8)}, MustAsk: []uint64{}, Expired: []uint64{6, 8}, Found: []lists.Case{CopyTooYoung}}},
		{"no_server_has_the_newest_number_that_is_young", lossFacts{Run: ofOld(9, 0, 10), Index: upToNine, Row: youngRow, Store: young, Nowhere: []uint64{6, 8, 9}},
			lossVerdict{EndsBefore: 9, Held: holdup{forYoung, 9}, Found: []lists.Case{CopyTooYoung}}},
	} {
		t.Run(each.name, func(t *testing.T) {
			got, read := judged(t, each.f, nil)
			require.Equal(t, each.want, got)
			require.Empty(t, read)
		})
	}

	cut := upToNine
	cut.Numbers, cut.Newest = cut.Numbers[:2], 8
	for _, each := range []struct {
		name         string
		seq          uint64
		index        mailrules.MailboxIndex
		row          native.FanoutRow
		store        bus.StreamInfo
		ended, known bool
	}{
		{"the_first_message_has_71_hours", 8, upToNine, youngRow, old, true, true},
		{"the_first_message_is_younger", 8, upToNine, row, young, false, false},
		{"an_empty_store_has_no_first_message", 8, upToNine, row, bus.StreamInfo{State: jetstream.StreamState{FirstSeq: 10, FirstTime: time.UnixMilli(hoursAgo(100))}}, false, false},
		{"a_store_without_a_time", 8, upToNine, row, bus.StreamInfo{State: jetstream.StreamState{Msgs: 1}}, false, false},
		{"the_newest_number_has_71_hours", 9, upToNine, row, young, true, true},
		{"the_newest_number_is_younger", 9, upToNine, youngRow, young, false, true},
		{"the_row_was_cut", 8, cut, row, young, false, false},
		{"the_rows_newest_number_again_after_a_recovery", 9, cut, row, young, false, false},
	} {
		t.Run("age_"+each.name, func(t *testing.T) {
			ended, known := hasEnded(lossNow, each.seq, each.index, each.row, each.store)
			require.Equal(t, each.ended, ended)
			require.Equal(t, each.known, known)
		})
	}
}

func TestALossBeginsWhereALaterEntryNamesTheLastOne(t *testing.T) {
	t.Parallel()
	waited := asksSince(lossNow-10*60_000, 8)
	unreadable := chains.Single{Found: chains.Unread}
	late := linked(9, 8)
	late.Header.MailboxID = "mail-a.11111111111111111111111111111111"
	for _, each := range []struct {
		name   string
		f      lossFacts
		stands map[uint64]chains.Single
		want   mailrules.MailboxLoss
		read   []uint64
	}{
		{"the_last_copy_proves_nothing", lossFacts{After: 6, Run: ofOld(8, 0, 1, linked(9, 8))},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"a_copy_of_the_earlier_mailbox_names_it", lossFacts{After: 6, Run: ofOld(8, 0, 1, late)},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"nothing_follows_the_loss", lossFacts{After: 6, Run: ofOld(8, 0, 1)},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"an_entry_behind_the_place", lossFacts{After: 2, Run: ofOld(8, 4, 1, linked(9, 8))},
			map[uint64]chains.Single{4: here(linked(4, 2))}, lostUpTo(4, 8, linkedAt(4)), []uint64{4}},
		{"a_gap_entry_counts", lossFacts{After: 2, Run: ofOld(8, 4, 1, linked(9, 8))},
			map[uint64]chains.Single{4: here(gapEntry(4, 2))}, lostUpTo(4, 8, linkedAt(4)), []uint64{4}},
		{"the_list_names_it", lossFacts{After: 6, Index: rowLists(2, 3, 6, 8, 9), Run: ofOld(8, 0, 1, linked(9, 8))},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"the_list_does_not_reach_it", lossFacts{After: 6, Index: rowLists(4, 6, 8, 9), Run: ofOld(8, 0, 1, linked(9, 8))},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"the_oldest_listed_one_names_it", lossFacts{After: 6, Index: rowLists(3, 6, 8, 9), Run: ofOld(8, 0, 1, linked(9, 8))},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostUpTo(0, 8, linkedAt(3)), []uint64{6, 3}},
		{"the_list_lacks_it", lossFacts{After: 6, Index: rowLists(2, 5, 6, 8, 9), Run: ofOld(8, 0, 1, linked(9, 8))},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: here(linked(3, 0))}, lostOpenly(0, 8), []uint64{6}},
		{"the_first_copy_of_the_session_is_the_last_one", lossFacts{After: 6, Run: ofOld(8, 0, 1)},
			map[uint64]chains.Single{6: here(linked(6, 0))}, lostOpenly(0, 8), []uint64{6}},
		{"the_page_begins_at_none", lossFacts{Run: ofOld(8, 0, 1)}, nil, lostOpenly(0, 8), nil},
		{"the_place_has_ended", lossFacts{After: 6, Run: ofOld(8, 0, 1)}, map[uint64]chains.Single{6: unreadable}, lostOpenly(0, 8), []uint64{6}},
		{"the_entry_has_ended", lossFacts{After: 6, Run: ofOld(8, 0, 1)},
			map[uint64]chains.Single{6: here(linked(6, 3)), 3: unreadable}, lostOpenly(0, 8), []uint64{6, 3}},
		{"no_answer_opens_the_start", lossFacts{After: 2, Run: ofOld(8, 4, 1)}, nil, lostOpenly(4, 8), []uint64{4}},
	} {
		t.Run(each.name, func(t *testing.T) {
			each.f.MustAsk = waited
			got, read := judged(t, each.f, each.stands)
			require.Equal(t, []mailrules.MailboxLoss{each.want}, got.Losses)
			require.Zero(t, got.EndsBefore)
			require.Equal(t, []lists.Case{CopyDamaged}, got.Found)
			require.Equal(t, each.read, read)
		})
	}

	for _, each := range []struct {
		name  string
		after uint64
		index mailrules.MailboxIndex
		run   chains.Run
		want  int64
		read  []uint64
	}{
		{"the_first_copy_names_the_place", 6, mailrules.MailboxIndex{}, passesBy(ofOld(0, 0, 1, linked(9, 6)), 8), linkedAt(6), []uint64{6}},
		{"a_copy_of_the_page_that_the_next_one_names", 6, mailrules.MailboxIndex{}, passesBy(ofOld(0, 0, 1, linked(7, 6), linked(9, 7)), 8), linkedAt(7), nil},
		{"a_gap_entry_of_the_page", 6, mailrules.MailboxIndex{}, passesBy(ofOld(0, 0, 1, gapEntry(7, 6), linked(9, 7)), 8), linkedAt(7), nil},
		{"a_copy_of_the_page_that_the_list_lacks", 6, rowLists(6, 8, 9), passesBy(ofOld(0, 0, 1, linked(7, 6), linked(9, 7)), 8), linkedAt(6), []uint64{6}},
	} {
		t.Run("beside_"+each.name, func(t *testing.T) {
			got, read := judged(t, lossFacts{After: each.after, Index: each.index, Run: each.run}, map[uint64]chains.Single{6: here(linked(6, 3))})
			require.Equal(t, []mailrules.MailboxLoss{lostAlone(8, each.want)}, got.Losses)
			require.Equal(t, each.read, read)
		})
	}
}

func TestEachNumberBesideTheChainHasItsOwnRange(t *testing.T) {
	t.Parallel()
	twice := []lists.Case{CopyBesideChain, CopyBesideChain}
	three := map[uint64]chains.Single{3: here(linked(3, 0)), 7: here(linked(7, 4)), 4: here(linked(4, 0))}
	for _, each := range []struct {
		name string
		f    lossFacts
		want lossVerdict
	}{
		{"two_that_the_row_lists", lossFacts{Index: rowLists(3, 4, 5, 6), Run: passesBy(ofOld(0, 0, 1, linked(3, 0), linked(6, 3)), 4, 5)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostAlone(4, linkedAt(3)), lostAlone(5, linkedAt(3))}, Found: twice}},
		{"two_above_the_place", lossFacts{After: 3, Index: rowLists(3, 4, 5, 6), Run: passesBy(ofOld(0, 0, 1, linked(6, 3)), 4, 5)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostAlone(4, linkedAt(3)), lostAlone(5, linkedAt(3))}, Found: twice}},
		{"one_below_the_place", lossFacts{After: 7, Run: passesBy(ofOld(0, 0, 1, linked(9, 7)), 5)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostAlone(5, linkedAt(4))}, Found: twice[:1]}},
		{"one_at_the_place", lossFacts{After: 7, Run: passesBy(ofOld(0, 0, 1), 7)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostAlone(7, linkedAt(4))}, Found: twice[:1]}},
		{"one_below_all_that_is_known", lossFacts{After: 7, Run: passesBy(ofOld(0, 0, 1, linked(9, 7)), 2)},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(1, 2)}, Found: twice[:1]}},
		{"beside_a_number_that_is_lost", lossFacts{After: 3, Run: passesBy(ofOld(8, 0, 9, linked(9, 8), linked(12, 9)), 10), Store: firstStored(hoursAgo(71))},
			lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(0, 8), lostAlone(10, linkedAt(9))}, Expired: []uint64{8}, Found: twice[:1]}},
		{"none_while_the_page_waits_for_a_lost_one", lossFacts{After: 3, Run: passesBy(ofOld(8, 0, 1, linked(9, 8)), 5, 10)},
			lossVerdict{EndsBefore: 8, Held: holdup{chains.ForCopy, 8}, MustAsk: []uint64{8}, Found: []lists.Case{ServerNotAsked}}},
	} {
		t.Run(each.name, func(t *testing.T) {
			got, _ := judged(t, each.f, three)
			require.Equal(t, each.want, got)
		})
	}

	t.Run("a_page_makes_one_gap_of_two_and_a_later_page_tells_neither_again", func(t *testing.T) {
		found, _ := judged(t, lossFacts{After: 3, Index: rowLists(3, 4, 5, 6), Run: passesBy(ofOld(0, 0, 1, linked(6, 3)), 4, 5)}, three)
		place := mailrules.Position{Seq: 3, LogSeq: 30}
		facts := mailrules.MailboxLossFacts{Losses: found.Losses, ID: "first", JoinedID: "joined", First: 1}
		noted := mailrules.NoteMailboxLoss(mailrules.MailboxNumbers{MailboxID: lossMailbox, Place: place}, place, facts)
		require.True(t, noted.Write)
		require.Equal(t, []mailrules.Gap{{ID: "first", Kind: "lost", Session: lossSession, MailboxID: lossMailbox, LastLost: 5, Since: linkedAt(3)}}, noted.Record.Gaps)
		facts.Losses, facts.ID = found.Losses[:1], "second"
		require.False(t, mailrules.NoteMailboxLoss(noted.Record, mailrules.Position{Seq: 6, LogSeq: 60}, facts).Write)
	})
}

func TestAPageBesideASplitChainReadsItsStartOnce(t *testing.T) {
	t.Parallel()
	readable := func(before uint64) *mailrules.StartEntry {
		return &mailrules.StartEntry{Readable: true, SessionMatches: true, Before: before}
	}
	passed := lossVerdict{Losses: []mailrules.MailboxLoss{lostOpenly(5, 6)}, Start: readable(4), Found: []lists.Case{CopyBesideChain}}
	silent, waits := chains.Single{Found: chains.NoAnswer}, lossVerdict{EndsBefore: 9, Held: holdup{chains.ForCopy, 7}, MustAsk: []uint64{7}}
	waitsForOld := waits
	waitsForOld.Held.why = chains.ForOld
	for _, each := range []struct {
		name  string
		first copies.Entry
		at    chains.Single
		since int64
		want  lossVerdict
		read  []uint64
	}{
		{"the_place_names_another_number", linked(9, 6), here(linked(7, 4)), 0, passed, []uint64{7}},
		{"a_gap_entry_comes_first", gapEntry(9, 6), here(linked(7, 4)), 0, passed, []uint64{7}},
		{"the_place_names_none", linked(9, 6), here(linked(7, 0)), 0,
			lossVerdict{Losses: passed.Losses, Start: readable(0), Found: passed.Found}, []uint64{7}},
		{"the_place_names_the_same_number", linked(9, 6), here(linked(7, 6)), 0, lossVerdict{Start: readable(6)}, []uint64{7}},
		{"the_place_has_ended", linked(9, 6), chains.Single{Found: chains.Below}, 0, lossVerdict{Start: &mailrules.StartEntry{}}, []uint64{7}},
		{"nothing_stands_at_the_place", linked(9, 6), chains.Single{Found: chains.Absent}, 0, lossVerdict{Start: &mailrules.StartEntry{}}, []uint64{7}},
		{"the_place_cannot_be_read", linked(9, 6), chains.Single{Found: chains.Unread}, 0, lossVerdict{Start: &mailrules.StartEntry{}}, []uint64{7}},
		{"the_place_is_of_another_session", linked(9, 6), chains.Single{Found: chains.Foreign}, 0, lossVerdict{Start: &mailrules.StartEntry{}}, []uint64{7}},
		{"no_answer", linked(9, 6), silent, 0, waits, []uint64{7}},
		{"no_answer_to_an_old_one", linked(9, 6), chains.Single{Found: chains.NoAnswer, Why: chains.ForOld}, 0, waitsForOld, []uint64{7}},
		{"no_answer_for_less_than_ten_minutes", linked(9, 6), silent, lossNow - 10*60_000 + 1, waits, []uint64{7}},
		{"no_answer_for_ten_minutes", linked(9, 6), silent, lossNow - 10*60_000, lossVerdict{Start: &mailrules.StartEntry{}}, []uint64{7}},
		{"an_answer_after_a_wait", linked(9, 6), here(linked(7, 4)), lossNow - 1, passed, []uint64{7}},
		{"the_first_entry_names_none", linked(9, 0), silent, 0, lossVerdict{}, nil},
		{"the_first_entry_names_the_place", linked(9, 7), silent, 0, lossVerdict{}, nil},
	} {
		for from, run := range map[string]chains.Run{"replica": ofReplica(each.first), "reader": ofOld(0, 0, 1, each.first)} {
			t.Run(each.name+"_from_the_"+from, func(t *testing.T) {
				f := lossFacts{After: 7, Run: run}
				if each.since != 0 {
					f.MustAsk = asksSince(each.since, 7)
				}
				got, read := judged(t, f, map[uint64]chains.Single{7: each.at})
				require.Equal(t, each.want, got)
				require.Equal(t, each.read, read)
			})
		}
	}
	t.Run("nothing_beside_the_chain_is_told_while_the_page_waits", func(t *testing.T) {
		got, _ := judged(t, lossFacts{After: 7, Run: passesBy(ofOld(0, 0, 1, linked(9, 6)), 5)}, nil)
		require.Equal(t, waits, got)
	})
}

func TestAWrongNewestNumberNeverSaysThatNothingWaits(t *testing.T) {
	t.Parallel()
	got, read := judged(t, lossFacts{After: 7, Index: rowLists(7, 9), Run: chains.Run{Stop: chains.Waits, Why: chains.ForNewest}}, nil)
	require.Equal(t, lossVerdict{Found: []lists.Case{NewestNotThere}}, got)
	require.Empty(t, read)
}
