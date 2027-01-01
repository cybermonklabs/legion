package chains

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func recovered(last, through uint64) stores.Identity {
	return identity(last, native.FanoutLoss{Before: strings.Repeat("1", 32), Through: through})
}

func fromBefore(row native.FanoutRow) native.FanoutRow {
	row.MailboxID = mailWas
	return row
}

func ofBefore(c *stored) { c.header.MailboxID = mailWas }

func TestARowFromBeforeARecoveryStillCounts(t *testing.T) {
	t.Parallel()
	whole := func(before uint64, numbers ...uint64) mailrules.MailboxIndex {
		return mailrules.MailboxIndex{Numbers: numbers, Before: before, Newest: numbers[len(numbers)-1]}
	}
	unnamed := fromBefore(rowOf(5, 10, 20, 30, 40))
	unnamed.MailboxID = "mail-a." + strings.Repeat("0", 32)
	for _, row := range []struct {
		name string
		row  native.FanoutRow
		at   stores.Identity
		want mailrules.MailboxIndex
	}{
		{"no_copy_yet", native.FanoutRow{}, recovered(1000, 30), mailrules.MailboxIndex{}},
		{"the_present_identity", rowOf(5, 10, 20, 30, 40), recovered(35, 30), whole(5, 10, 20, 30, 40)},
		{"up_to_the_end_that_stayed_right", fromBefore(rowOf(5, 10, 20, 30, 40)), recovered(1000, 30), whole(5, 10, 20, 30)},
		{"between_two_numbers", fromBefore(rowOf(5, 10, 20, 30, 40)), recovered(1000, 29), whole(5, 10, 20)},
		{"nobody_knows_the_end", fromBefore(rowOf(5, 10, 20, 30, 40)), identity(20, native.FanoutLoss{}), whole(5, 10, 20)},
		{"an_identity_before_the_earlier_one", unnamed, recovered(20, 10), whole(5, 10, 20)},
		{"only_the_number_below_the_list_stands", fromBefore(rowOf(5, 10, 20, 30, 40)), recovered(1000, 7), mailrules.MailboxIndex{Newest: 5}},
		{"no_number_of_the_row_stands", fromBefore(rowOf(5, 10, 20, 30, 40)), recovered(1000, 3), mailrules.MailboxIndex{Newest: 3}},
		{"the_first_copy_of_the_session_is_lost", fromBefore(rowOf(0, 10)), recovered(1000, 7), mailrules.MailboxIndex{}},
		{"a_row_without_older_numbers_proves_no_beginning", native.FanoutRow{Copy: 10, MailboxID: mailNow}, recovered(1000, 7), whole(9, 10)},
	} {
		t.Run(row.name, func(t *testing.T) { require.Equal(t, row.want, Index(row.row, row.at)) })
	}

	for _, row := range []struct {
		name  string
		row   native.FanoutRow
		at    stores.Identity
		plant func(*box)
		want  []uint64
	}{
		{"copies_up_to_the_end_go_out", fromBefore(rowOf(5, 10, 20, 30, 40)), recovered(1000, 30), func(b *box) { delete(b.values, 40) }, []uint64{10, 20, 30}},
		{"copies_go_out_where_nobody_knows_the_end", fromBefore(rowOf(5, 10, 20, 30, 40)), identity(30, native.FanoutLoss{}), func(b *box) { delete(b.values, 40) }, []uint64{10, 20, 30}},
		{"a_copy_above_the_end_goes_out_by_its_link", rowOf(5, 10, 20, 30, 40), recovered(1000, 25), func(*box) {}, []uint64{10, 20, 30, 40}},
		{"new_copies_follow", rowOf(5, 10, 20, 30, 40, 50), recovered(1000, 40), func(b *box) { b.holds(50, 40) }, []uint64{10, 20, 30, 40, 50}},
		{"the_newest_that_still_stands_is_not_listed", fromBefore(rowOf(10, 20, 30, 40)), recovered(1000, 15), func(b *box) { b.holds(10, 0, ofBefore) }, []uint64{10}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.at = row.at
				for _, seq := range []uint64{10, 20, 30, 40} {
					b.holds(seq, max(seq-10, 5), ofBefore)
				}
				row.plant(b)
				run, asked := b.walks(Start{After: 5, Row: row.row})
				requireRun(t, run, row.want, Complete, "")
				require.Empty(t, asked)
			})
		})
	}

	t.Run("a_page_waits_where_no_number_of_the_row_stands", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.at = recovered(1000, 9)
			old := &oldReader{says: answers(OldRun{WrongRow: true})}
			run := b.walksWith(old, Start{After: 5, Row: fromBefore(rowOf(10, 20, 30, 40))})
			requireRun(t, run, nil, Waits, ForNewest)
			require.Equal(t, []uint64{9}, old.asked[0].Listed)
		})
	})

	t.Run("a_copy_above_the_end_names_a_lost_number", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.at = recovered(1000, 25)
			b.holds(40, 30, ofBefore)
			late, err := copies.Read(b.values[40])
			require.NoError(t, err)
			lost := Lost{Gone: 30, First: 1}
			old := &oldReader{says: answers(OldRun{Entries: []copies.Entry{late}, Lost: lost})}
			run := b.walksWith(old, Start{After: 20, Row: rowOf(5, 10, 20, 30, 40)})
			require.Equal(t, Run{Entries: []copies.Entry{late}, Lost: lost, Stop: Complete}, run)
			require.Len(t, old.asked, 1)
			require.Equal(t, []uint64{40, 30}, old.asked[0].Listed)
			require.True(t, old.asked[0].Misfit)
		})
	})
}
