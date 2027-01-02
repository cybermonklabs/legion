package calls

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type servers struct {
	chains.Old
	asked [][]chains.Wanted
	says  func(chains.Wanted) chains.Reading
}

func (s *servers) Entries(_ context.Context, _ stores.Identity, wanted []chains.Wanted) ([]chains.Reading, error) {
	s.asked = append(s.asked, wanted)
	read := make([]chains.Reading, len(wanted))
	for i, each := range wanted {
		read[i] = s.says(each)
	}
	return read, nil
}

func toldMissing(numbers ...uint64) mailrules.MailboxNumbers {
	record := mailrules.MailboxNumbers{MailboxID: lossMailbox, Place: mailrules.Position{Seq: 500}, OthersPlace: mailrules.Position{Seq: 500}}
	for _, seq := range numbers {
		record.MustAsk = append(record.MustAsk, mailrules.CopyQuestion{Seq: seq, Since: lossNow})
		record.NotedLost = append(record.NotedLost, mailrules.NumberRange{From: seq, To: seq})
	}
	return record
}

func TestOneQuestionNamesAHundredNumbersAndTheLostOnesFirst(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.UnixMilli(lossNow))
	old := &servers{says: func(each chains.Wanted) chains.Reading { return chains.Reading{Found: chains.NoAnswer} }}
	calls := New(Settings{Clock: clock, Walker: &chains.Walker{Clock: clock, Old: old}})
	p := newPage(t)
	p.lists(sleeper, recordAt(500), rowOn(500, 501, 502), chains.Run{Stop: chains.More, Lost: chains.Lost{Gone: 502, First: 1}}).numbers = toldMissing(upTo(150)...)
	p.lists(replacer, recordAt(500), native.FanoutRow{}, ofReplica()).numbers = toldMissing(upTo(150)...)
	for _, box := range p.boxes {
		box.begins(nil)
	}
	asks := func() []chains.Wanted {
		t.Helper()
		old.asked = nil
		call := &mailCall{Calls: calls, caller: Caller{Session: replacer}, walker: *calls.settings.Walker}
		call.asksOld(t.Context(), stores.Identity{Name: lossMailbox}, p.boxes, lossNow)
		require.LessOrEqual(t, len(old.asked), 1, "one question")
		if len(old.asked) == 0 {
			return nil
		}
		return old.asked[0]
	}
	lost := []chains.Wanted{{Session: sleeper, Seq: 501}, {Session: sleeper, Seq: 502}}
	first := asks()
	require.Len(t, first, 100)
	require.Equal(t, lost, first[:2])
	named := map[chains.Wanted]bool{}
	for _, each := range first {
		require.False(t, named[each], "%v is named twice", each)
		named[each] = true
	}
	require.Equal(t, lost, asks(), "the late ones wait for a minute")
	clock.Advance(lateEvery)
	require.NotEqual(t, first, asks(), "each question takes others")
}

func TestTheSessionsReadAgainInTurn(t *testing.T) {
	t.Parallel()
	turns := 0
	for i := range 1000 {
		if inTurn(fmt.Sprintf("ses_%d", i), lossNow) {
			turns++
		}
	}
	require.InDelta(t, 150, turns, 30, "a turn is 90 seconds in ten minutes")
}

func TestAReportLeavesTheQuestionForLateCopiesToTheSession(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.UnixMilli(lossNow))
	old := &servers{says: func(chains.Wanted) chains.Reading { return chains.Reading{Found: chains.NoAnswer} }}
	calls := New(Settings{Clock: clock, Walker: &chains.Walker{Clock: clock, Old: old}})
	p := newPage(t)
	p.lists(replacer, recordAt(500), native.FanoutRow{}, ofReplica()).numbers = toldMissing(5)
	p.boxes[0].begins(nil)
	asks := func(reports bool) [][]chains.Wanted {
		call := &mailCall{Calls: calls, caller: Caller{Session: replacer}, walker: *calls.settings.Walker, reports: reports}
		call.asksOld(t.Context(), stores.Identity{Name: lossMailbox}, p.boxes, lossNow)
		return old.asked
	}
	require.Empty(t, asks(true))
	require.Equal(t, [][]chains.Wanted{{{Session: replacer, Seq: 5}}}, asks(false))
}

func TestALateCopyWaitsUntilAReceiptHasMadeRoom(t *testing.T) {
	t.Parallel()
	p := newPage(t)
	record := toldMissing(5, 7)
	for seq := range uint64(255) {
		record.Late = append(record.Late, mailrules.LateCopy{Position: mailrules.Position{Seq: 100 + seq}, GivenAt: lossNow})
	}
	reads := func() *mailbox {
		t.Helper()
		box := p.goesOn(replacer, record, rowOn(0, 500), ofReplica())
		box.old = fromOld{}
		for _, seq := range []uint64{5, 7} {
			box.old[seq] = chains.Reading{Found: chains.Here, Entry: copies.Entry{Seq: seq, Header: native.CopyHeader{LogID: pageLog, LogSeq: 10 * seq}}}
		}
		p.reads()
		record = box.numbers
		return box
	}
	box := reads()
	require.Len(t, box.numbers.Late, 256)
	require.Equal(t, mailrules.LateCopy{Position: mailrules.Position{Seq: 5, LogID: pageLog, LogSeq: 50}, GivenAt: lossNow + 1}, box.numbers.Late[255])
	require.Equal(t, asksSince(lossNow, 7), box.numbers.MustAsk)
	require.Equal(t, asksSince(lossNow, 7), reads().numbers.MustAsk)
	record.Late = record.Late[1:]
	box = reads()
	require.Empty(t, box.numbers.MustAsk)
	require.EqualValues(t, 7, box.numbers.Late[255].Position.Seq)
}

func TestWhatOtherServersSayOfALateNumber(t *testing.T) {
	t.Parallel()
	entry := directTo(replacer, 5, 0)
	for name, row := range map[string]struct {
		read chains.Reading
		late bool
		asks bool
	}{
		"one_has_it":          {chains.Reading{Entry: entry, Found: chains.Here}, true, false},
		"one_has_a_gap_there": {chains.Reading{Entry: gapEntry(5, 0), Found: chains.Here}, false, false},
		"none_has_it":         {chains.Reading{Found: chains.Nowhere}, false, false},
		"none_can_read_it":    {chains.Reading{Found: chains.Unread}, false, false},
		"it_is_of_another":    {chains.Reading{Found: chains.Foreign}, false, false},
		"one_is_silent":       {chains.Reading{Found: chains.NoAnswer}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPage(t)
			box := p.goesOn(replacer, toldMissing(5), rowOn(0, 500), ofReplica())
			box.old = fromOld{5: row.read}
			p.reads()
			require.Equal(t, row.late, len(box.numbers.Late) != 0)
			require.Equal(t, row.asks, len(box.numbers.MustAsk) != 0)
		})
	}

	t.Run("nobody_was_asked", func(t *testing.T) {
		t.Parallel()
		p := newPage(t)
		box := p.goesOn(replacer, toldMissing(5), rowOn(0, 500), ofReplica())
		p.reads()
		require.Empty(t, box.numbers.Late)
		require.Len(t, box.numbers.MustAsk, 1)
	})
}
