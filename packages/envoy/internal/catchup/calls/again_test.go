package calls

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var givenFrom = hoursAgo(72)

func givenOf(page native.SessionMailPage) (given []string) {
	for _, copied := range page.GivenAgain {
		given = append(given, fmt.Sprint(copied.Session, " ", copied.Seq, " of ", int64(copied.GivenAt)-givenFrom))
	}
	return given
}

func givesAgain(record *stores.Session, next, to uint64) {
	record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":%d,"to":%d,"since":%d,"given_at":%d}`, lossMailbox, next, to, hoursAgo(10), givenFrom+77))
}

func lateAt(numbers ...uint64) json.RawMessage {
	var out []string
	for _, seq := range numbers {
		out = append(out, fmt.Sprintf(`{"seq":%d,"log_seq":%d,"given_at":%d}`, seq, 10*seq, givenFrom+100+int64(seq)))
	}
	return json.RawMessage("[" + strings.Join(out, ",") + "]")
}

func lateIn(numbers mailrules.MailboxNumbers) (seqs []uint64) {
	for _, late := range numbers.Late {
		seqs = append(seqs, late.Position.Seq)
	}
	return seqs
}

func upTo(last uint64) (numbers []uint64) {
	for seq := uint64(1); seq <= last; seq++ {
		numbers = append(numbers, seq)
	}
	return numbers
}

func (p *paged) holds(entries ...copies.Entry) {
	for _, entry := range entries {
		p.stands[entry.Seq] = single{entry, chains.Here}
	}
}

func TestMailGivenAgainFillsOnlyWhatIsLeft(t *testing.T) {
	t.Parallel()

	t.Run("sixteen_at_most_and_the_lowest_first", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		record := recordAt(30)
		record.Late = lateAt(3, 1)
		givesAgain(&record, 5, 30)
		for _, seq := range upTo(30) {
			p.holds(directTo(replacer, seq, seq-1))
		}
		box := p.lists(replacer, record, rowOn(0, append(upTo(30), 40)...), ofReplica(directTo(replacer, 40, 30)))
		page := p.reads()
		require.Equal(t, []string{"ses_a 40"}, numbersOf(page))
		require.Equal(t, uint64(40), page.Through[replacer].Seq)
		require.False(t, page.More, "mail given again does not count for more")
		require.Zero(t, page.RetryAfterMs)
		given := givenOf(page)
		require.Len(t, given, 16)
		require.Equal(t, []string{"ses_a 1 of 101", "ses_a 3 of 103", "ses_a 5 of 77", "ses_a 6 of 77"}, given[:4])
		require.Equal(t, "ses_a 18 of 77", given[15])
		require.Equal(t, uint64(5), box.numbers.GivenAgain.Next, "only a receipt moves it past what was given")
		require.Len(t, box.numbers.Late, 2)
		require.Equal(t, 16, p.fates[Repeated])
		require.LessOrEqual(t, len(p.asked), 24)
	})

	t.Run("what_nobody_gets_any_more_is_passed", func(t *testing.T) {
		t.Parallel()
		input, err := native.AgentInputSubject("alpha", replacer, native.AgentInputInstruction)
		require.NoError(t, err)
		p := newPage(t)
		old := directTo(replacer, 1, 0)
		old.Header.LogTime = (hoursAgo(10) - 1) * 1_000_000
		removed := directTo(replacer, 2, 1)
		removed.Header.Kind, removed.Body, removed.Removed = native.SessionMailCopyKindProjectRemoved, nil, &native.RemovalBody{OriginProject: "ALPHA", FirstAt: 1}
		hidden := linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", 4, 3)
		p.private.Projects = []string{"SECRET"}
		p.holds(old, removed, linkedOn(replacer, input, 3, 2), hidden, directTo(replacer, 6, 5))
		p.stands[5] = single{found: chains.Below}
		record := recordAt(8)
		givesAgain(&record, 1, 8)
		box := p.lists(replacer, record, rowOn(0, upTo(8)...), ofReplica())
		require.Equal(t, []string{"ses_a 6 of 77"}, givenOf(p.reads()))
		require.Equal(t, uint64(6), box.numbers.GivenAgain.Next)
		require.Empty(t, p.late)

		p = newPage(t)
		p.holds(old, removed)
		p.stands[3] = single{found: chains.Nowhere}
		record = recordAt(3)
		givesAgain(&record, 1, 3)
		box = p.lists(replacer, record, rowOn(0, 1, 2, 3), ofReplica())
		require.Empty(t, givenOf(p.reads()))
		require.Nil(t, box.numbers.GivenAgain, "nothing of it is left")
	})

	t.Run("a_late_copy_stays_until_it_ends", func(t *testing.T) {
		t.Parallel()
		for name, store := range map[string]bus.StreamInfo{"its first message is old": firstStored(hoursAgo(72)), "it is young": firstStored(lossNow), "there is none": {}} {
			p := newPage(t)
			p.store = store
			p.private.Projects = []string{"SECRET"}
			p.holds(linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", 2, 1), directTo(replacer, 3, 2))
			p.stands[1], p.stands[4], p.stands[5] = single{found: chains.Below}, single{found: chains.Absent}, single{found: chains.NoAnswer}
			p.stands[6], p.stands[7], p.stands[8] = single{found: chains.Nowhere}, single{found: chains.Below}, single{found: chains.Unread}
			record, row := recordAt(9), rowOn(0, upTo(9)...)
			record.Late = lateAt(upTo(8)...)
			box := p.lists(replacer, record, row, ofReplica())
			require.Equal(t, []string{"ses_a 3 of 103"}, givenOf(p.reads()), name)
			require.ElementsMatch(t, upTo(8), p.late)
			require.Equal(t, []uint64{1, 2, 3, 4, 5, 7}, lateIn(box.numbers), "%s: only the word of all three servers ends a young one, and a later reader can have other rights", name)

			p.now += 105
			box = p.goesOn(replacer, box.numbers, row, ofReplica())
			require.Empty(t, givenOf(p.reads()))
			require.Equal(t, []uint64{7}, p.asked, "%s: what was given 72 hours ago has ended", name)
			require.Equal(t, []uint64{7}, lateIn(box.numbers), name)
		}
	})

	t.Run("hidden_ones_take_no_place", func(t *testing.T) {
		t.Parallel()
		const secret = "notifications.dispatch.issue.SECRET-1.comment"
		for _, row := range []struct {
			hidden uint64
			size   int
			late   bool
		}{{15, 0, true}, {16, 0, true}, {255, 0, true}, {24, mailrules.AnswerMaxBytes / 8, true}, {15, 0, false}, {24, 0, false}} {
			p := newPage(t)
			p.private.Projects = []string{"SECRET"}
			for _, seq := range upTo(row.hidden) {
				hidden := linkedOn(replacer, secret, seq, seq-1)
				hidden.Body.Body = strings.Replace(hidden.Body.Body, "secret text", strings.Repeat("x", row.size), 1)
				p.holds(hidden)
			}
			visible := row.hidden + 1
			p.holds(directTo(replacer, visible, row.hidden))
			record, by := recordAt(visible), uint64(77)
			if row.late {
				record.Late, by = lateAt(upTo(visible)...), 100+visible
			} else {
				givesAgain(&record, 1, visible)
			}
			box := p.lists(replacer, record, rowOn(0, upTo(visible)...), ofReplica())
			require.Equal(t, []string{fmt.Sprintf("ses_a %d of %d", visible, by)}, givenOf(p.reads()), "%+v", row)
			if row.late {
				require.Len(t, box.numbers.Late, int(visible), "a later reader can have other rights")
			}
		}
	})

	t.Run("the_next_call_goes_on_behind_hidden_ones", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		p.private.Projects = []string{"SECRET"}
		for _, seq := range upTo(30) {
			hidden := linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", seq, seq-1)
			hidden.Body.Body = strings.Replace(hidden.Body.Body, "secret text", strings.Repeat("x", mailrules.AnswerMaxBytes/2), 1)
			p.holds(hidden)
		}
		p.holds(directTo(replacer, 31, 30))
		record := recordAt(31)
		record.Late = lateAt(upTo(31)...)
		pages := func() []string {
			p.boxes, p.asked = nil, nil
			p.lists(replacer, record, rowOn(0, upTo(31)...), ofReplica())
			return givenOf(p.reads())
		}
		require.Empty(t, pages())
		require.ElementsMatch(t, upTo(16), p.asked, "eight megabytes of hidden text are the most of one call")
		p.taken = mailrules.AnswerMaxBytes
		require.Empty(t, pages())
		require.Empty(t, p.asked, "a page that other mail fills reads none, and forgets no place")
		p.taken = 0
		require.Equal(t, []string{"ses_a 31 of 131"}, pages())
		require.ElementsMatch(t, []uint64{17, 18, 19, 20, 21, 22, 23, 24}, p.asked[:8], "it does not begin at the same ones")
	})

	t.Run("the_next_call_goes_on_where_the_time_ended", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			late, endsAt uint64
			asked, next  []uint64
		}{
			{30, 3, upTo(8), []uint64{9, 10, 11, 12, 13, 14, 15, 16}},
			{12, 10, upTo(12), []uint64{9, 10, 11, 12, 1, 2, 3, 4}},
		} {
			p := newPage(t)
			p.private.Projects = []string{"SECRET"}
			for _, seq := range upTo(row.late) {
				p.holds(linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", seq, seq-1))
			}
			record := recordAt(row.late)
			record.Late = lateAt(upTo(row.late)...)
			pages := func(endsAt uint64) {
				p.boxes, p.asked, p.endsAt = nil, nil, endsAt
				p.lists(replacer, record, rowOn(0, upTo(row.late)...), ofReplica())
				require.Empty(t, givenOf(p.reads()))
			}
			pages(row.endsAt)
			require.ElementsMatch(t, row.asked, p.asked, "nothing is asked for once the time is over")
			pages(0)
			require.ElementsMatch(t, row.next, p.asked[:8], "a group that the time cut off is asked for again")
		}
	})

	t.Run("a_late_copy_without_an_answer_holds_up_no_other", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		p.private.Projects = []string{"SECRET"}
		p.holds(linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", 2, 1), directTo(sleeper, 9, 0), directTo(replacer, 7, 5))
		p.stands[5] = single{found: chains.NoAnswer}
		own, others := recordAt(7), recordAt(9)
		own.Late, others.Late = lateAt(2, 5), lateAt(9)
		p.lists(replacer, own, rowOn(0, 2, 5, 7), ofReplica())
		require.Empty(t, givenOf(p.reads()))
		own.Late = lateAt(2, 5, 7)
		for range 2 {
			p.boxes = nil
			p.lists(sleeper, others, rowOn(0, 9), ofReplica())
			p.lists(replacer, own, rowOn(0, 2, 5, 7), ofReplica())
			require.Equal(t, []string{"ses_p 9 of 109", "ses_a 7 of 107"}, givenOf(p.reads()))
		}
	})

	t.Run("eight_late_copies_without_an_answer_are_the_most_of_one_call", func(t *testing.T) {
		t.Parallel()
		for _, found := range []chains.Found{chains.Absent, chains.Below, chains.NoAnswer} {
			p := newPage(t)
			for _, seq := range upTo(20) {
				p.stands[seq] = single{found: found}
			}
			p.holds(directTo(replacer, 21, 20))
			record := recordAt(21)
			record.Late = lateAt(upTo(21)...)
			for _, row := range []struct {
				asked []uint64
				given []string
			}{
				{upTo(8), nil},
				{[]uint64{9, 10, 11, 12, 13, 14, 15, 16}, nil},
				{[]uint64{17, 18, 19, 20, 21, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, []string{"ses_a 21 of 121"}},
			} {
				p.boxes, p.asked = nil, nil
				p.lists(replacer, record, rowOn(0, append(upTo(21), 40)...), ofReplica(directTo(replacer, 40, 21)))
				page := p.reads()
				require.Equal(t, []string{"ses_a 40"}, numbersOf(page), "the other mail comes with each page")
				require.Equal(t, row.given, givenOf(page), found)
				require.ElementsMatch(t, row.asked, p.asked, found)
			}
		}
	})

	t.Run("an_unanswered_copy_of_a_stretch_holds_up_its_own_stretch_alone", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		p.holds(directTo(replacer, 1, 0), directTo(replacer, 3, 2), directTo(replacer, 5, 3))
		p.holds(directTo(sleeper, 12, 11))
		p.stands[2], p.stands[11] = single{found: chains.NoAnswer}, single{found: chains.NoAnswer}
		others, record := recordAt(12), recordAt(5)
		givesAgain(&others, 11, 12)
		p.lists(sleeper, others, rowOn(0, 11, 12), ofReplica())
		record.Late = lateAt(5)
		givesAgain(&record, 1, 3)
		box := p.lists(replacer, record, rowOn(0, 1, 2, 3, 5), ofReplica())
		page := p.reads()
		require.Equal(t, []string{"ses_a 1 of 77", "ses_a 5 of 105"}, givenOf(page))
		var receipts []mailrules.ReplayReceipt
		for _, given := range page.GivenAgain {
			receipts = append(receipts, mailrules.ReplayReceipt{GivenAt: int64(given.GivenAt), Session: given.Session, Seq: given.Seq})
		}
		require.Equal(t, uint64(2), mailrules.AdvanceReplay(box.numbers.GivenAgain, receipts).Next)
	})

	t.Run("it_ends_before_what_cannot_be_judged", func(t *testing.T) {
		t.Parallel()
		for _, silent := range []bool{false, true} {
			p := newPage(t)
			p.private.State = visible.ListPartial
			p.holds(directTo(replacer, 1, 0), eventAt(2, 1), directTo(replacer, 3, 2))
			if silent {
				p.stands[2] = single{found: chains.NoAnswer}
			}
			record := recordAt(3)
			givesAgain(&record, 1, 3)
			box := p.lists(replacer, record, rowOn(0, 1, 2, 3), ofReplica())
			page := p.reads()
			require.Equal(t, []string{"ses_a 1 of 77"}, givenOf(page))
			require.Zero(t, page.RetryAfterMs, "it holds up nothing")
			require.Equal(t, uint64(1), box.numbers.GivenAgain.Next)
		}
	})

	t.Run("a_stretch_that_the_row_does_not_list_waits", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		record := recordAt(8)
		givesAgain(&record, 1, 8)
		box := p.lists(replacer, record, rowOn(5, 6, 7, 8), ofReplica())
		require.Empty(t, givenOf(p.reads()))
		require.Empty(t, p.asked)
		require.Equal(t, uint64(1), box.numbers.GivenAgain.Next, "a receipt for 6 would settle all that lies below it")
	})

	t.Run("the_mail_of_replaced_sessions_first", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		others, own := recordAt(9), recordAt(9)
		others.Late, own.Late = lateAt(9), lateAt(2)
		p.holds(directTo(sleeper, 9, 0), directTo(replacer, 2, 0))
		p.lists(sleeper, others, rowOn(0, 9), ofReplica())
		p.lists(replacer, own, rowOn(0, 2, 9), ofReplica())
		require.Equal(t, []string{"ses_p 9 of 109", "ses_a 2 of 102"}, givenOf(p.reads()))
	})

	t.Run("only_what_fits_behind_the_page", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		large := directTo(replacer, 40, 3)
		large.Body.Body = strings.Replace(large.Body.Body, "secret text", strings.Repeat("x", mailrules.AnswerMaxBytes-4000), 1)
		record := recordAt(3)
		record.Late = lateAt(1, 2, 3)
		for seq := uint64(1); seq <= 3; seq++ {
			late := directTo(replacer, seq, seq-1)
			late.Body.Body = strings.Replace(late.Body.Body, "secret text", strings.Repeat("y", 1000), 1)
			p.holds(late)
		}
		p.lists(replacer, record, rowOn(0, 1, 2, 3, 40), ofReplica(large))
		page := p.reads()
		require.Equal(t, []string{"ses_a 40"}, numbersOf(page))
		require.Less(t, len(page.GivenAgain), 3)
		require.NotEmpty(t, page.GivenAgain)
		size, err := native.SessionMailPageSize(gapID, page)
		require.NoError(t, err)
		require.LessOrEqual(t, size, mailrules.AnswerMaxBytes)
		require.False(t, page.More)
	})

	t.Run("none_beside_the_gaps_of_a_full_record", func(t *testing.T) {
		t.Parallel()
		box := &mailbox{}
		given, err := addAgain(mailrules.PageDecision{GapsFull: true}, []*givenCopy{{box: box, out: &native.SessionGivenCopy{GivenAt: 1}}})
		require.NoError(t, err)
		require.Empty(t, given)
	})
}

func TestOnlyTheFirstPageNamesWhatTheHostHasHandled(t *testing.T) {
	t.Parallel()
	for _, after := range []map[string]uint64{nil, {replacer: 5}} {
		p := newPage(t)
		p.request.After = after
		record := recordAt(5)
		record.Handled = json.RawMessage(`{"log_id":"log-a.v1","log_seq":40,"message_id":"` + strings.Repeat("a", 64) + `"}`)
		p.lists(replacer, record, rowOn(0, 5, 9), ofReplica(directTo(replacer, 9, 5)))
		require.Equal(t, after == nil, p.reads().HostHandled != nil)
	}
	p := newPage(t)
	p.lists(replacer, recordAt(5), rowOn(0, 5), ofReplica())
	require.Nil(t, p.reads().HostHandled)
}
