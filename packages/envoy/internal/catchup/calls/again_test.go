package calls

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func givenOf(page native.SessionMailPage) (given []string) {
	for _, copied := range page.GivenAgain {
		given = append(given, fmt.Sprint(copied.Session, " ", copied.Seq, " of ", copied.GivenAt))
	}
	return given
}

func givesAgain(record *stores.Session, next, to uint64) {
	record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":%d,"to":%d,"since":%d,"given_at":77}`, lossMailbox, next, to, hoursAgo(10)))
}

func lateAt(numbers ...uint64) json.RawMessage {
	var out []string
	for _, seq := range numbers {
		out = append(out, fmt.Sprintf(`{"seq":%d,"log_seq":%d,"given_at":%d}`, seq, 10*seq, 100+seq))
	}
	return json.RawMessage("[" + strings.Join(out, ",") + "]")
}

func upTo(last uint64) (numbers []uint64) {
	for seq := uint64(1); seq <= last; seq++ {
		numbers = append(numbers, seq)
	}
	return numbers
}

func (p *paged) holds(entries ...copies.Entry) {
	for _, entry := range entries {
		p.stands[entry.Seq] = single{entry: entry, found: chains.Here}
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

		p = newPage(t)
		p.holds(old, removed)
		record = recordAt(2)
		givesAgain(&record, 1, 2)
		box = p.lists(replacer, record, rowOn(0, 1, 2), ofReplica())
		require.Empty(t, givenOf(p.reads()))
		require.Nil(t, box.numbers.GivenAgain, "nothing of it is left")
	})

	t.Run("a_late_copy_stays_until_it_ends", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		p.private.Projects = []string{"SECRET"}
		p.holds(linkedOn(replacer, "notifications.dispatch.issue.SECRET-1.comment", 2, 1), directTo(replacer, 3, 2))
		p.stands[1] = single{found: chains.Below}
		record := recordAt(8)
		record.Late = lateAt(1, 2, 3)
		box := p.lists(replacer, record, rowOn(0, upTo(8)...), ofReplica())
		require.Equal(t, []string{"ses_a 3 of 103"}, givenOf(p.reads()))
		require.Equal(t, []uint64{2, 3}, []uint64{box.numbers.Late[0].Position.Seq, box.numbers.Late[1].Position.Seq}, "a later reader can have other rights")
		require.Len(t, box.numbers.Late, 2)
	})

	t.Run("it_ends_before_what_cannot_be_judged", func(t *testing.T) {
		t.Parallel()
		for _, silent := range []bool{false, true} {
			p := newPage(t)
			p.private.State = visible.ListUnread
			p.holds(directTo(replacer, 1, 0), slackAt(2, 1), directTo(replacer, 3, 2))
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

	t.Run("the_reader_of_old_copies_brings_what_the_row_does_not_list", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name  string
			older chains.Run
			given []string
			next  uint64
		}{
			{"a_part_of_it", chains.Run{Entries: []copies.Entry{directTo(replacer, 2, 0), directTo(replacer, 4, 2)}, Stop: chains.More, Lost: chains.Lost{First: 1}}, []string{"ses_a 2 of 77", "ses_a 4 of 77"}, 1},
			{"all_of_it_and_more", chains.Run{Entries: []copies.Entry{directTo(replacer, 2, 0), directTo(replacer, 9, 2)}, Stop: chains.More, Lost: chains.Lost{First: 1}}, []string{"ses_a 2 of 77"}, 1},
			{"what_has_ended_is_passed", chains.Run{Entries: []copies.Entry{directTo(replacer, 4, 3)}, Stop: chains.More, Lost: chains.Lost{Gone: 3, First: 4}}, []string{"ses_a 4 of 77"}, 4},
			{"what_the_store_has_lost_waits", chains.Run{Entries: []copies.Entry{directTo(replacer, 4, 3)}, Stop: chains.More, Lost: chains.Lost{Gone: 3, First: 1}}, nil, 1},
			{"nothing_is_left_of_it", chains.Run{Stop: chains.Complete, Lost: chains.Lost{Gone: 9, First: 10}}, nil, 0},
			{"nothing_of_the_session_stands_there", chains.Run{Entries: []copies.Entry{directTo(replacer, 9, 0)}, Stop: chains.Complete}, nil, 0},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				p := newPage(t)
				p.older = row.older
				record := recordAt(8)
				givesAgain(&record, 1, 8)
				box := p.lists(replacer, record, rowOn(5, 6, 7, 8, 9), chains.Run{Stop: chains.Waits, Why: chains.ForCopy})
				require.Equal(t, row.given, givenOf(p.reads()))
				require.Equal(t, []uint64{0}, p.oldAfter)
				require.Empty(t, p.asked, "the reader has read them")
				if row.next == 0 {
					require.Nil(t, box.numbers.GivenAgain)
				} else {
					require.Equal(t, row.next, box.numbers.GivenAgain.Next)
				}
			})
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
		large.Body.Body = strings.Replace(large.Body.Body, "secret text", strings.Repeat("x", answerMaxBytes-4000), 1)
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
		require.LessOrEqual(t, size, answerMaxBytes)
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
