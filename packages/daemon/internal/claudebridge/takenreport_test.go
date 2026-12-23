package claudebridge

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// The report a restart makes of a take with its turn incomplete (reportIncomplete) is what that
// take's cannot-tell answer and line carry (takenOf), whatever the journal holds of it: its tool
// names deduplicated in their order, empty names dropped, each cut to Dispatch's bound of 200
// bytes at a character's start, and the list cut to Dispatch's bound of 64. A bridge that keeps
// the names as given sends a report Dispatch refuses; one that reads only the journal tells the
// client row_unsaved or nothing for a turn it found incomplete.
func TestAReportOfATakeWithItsTurnIncompleteIsWhatItsCannotTellAnswerCarries(t *testing.T) {
	long := strings.Repeat("a", takenToolNameMaxBytes-1) + "é"
	names := []string{"Bash", "", "Read", "Bash", long}
	for i := range takenToolNamesMax {
		names = append(names, fmt.Sprintf("mcp__tool_%d", i))
	}
	b := &bridge{}
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	if got := b.takenOf(a); got != nil {
		t.Fatalf("takenOf a take nothing reported is %+v, want none", got)
	}
	b.reportIncomplete(a, takenReport{Reason: takenTurnIncomplete, Tools: names, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true})
	kept := append([]string{"Bash", "Read", long[:takenToolNameMaxBytes-1]}, names[5:5+takenToolNamesMax-3]...)
	want := takenReport{Reason: takenTurnIncomplete, Tools: kept, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true}
	got := b.takenOf(a)
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("takenOf the reported take is %+v, want %+v", got, want)
	}
	if other := b.takenOf(JournalAttempt{ID: "send", UUID: otherUUID}); other != nil {
		t.Fatalf("takenOf another attempt of the message is %+v, want none", other)
	}
}

// A take that its echo or a result proves, with no report of a restart, carries row_unsaved on its
// cannot-tell answer and line; a newer take of the attempt by its row carries nothing, and once the
// attempt's settled line is acknowledged its take carries nothing, nor does a restart's report of
// it. A bridge that reads an older take record, or keeps a settled one, tells the client the take
// is unsaved after a sync covered its row.
func TestTheReportOfATakeFollowsItsNewestTakeRecordUntilItsSettledLineIsAcknowledged(t *testing.T) {
	b := &bridge{}
	echoed, restarted := JournalAttempt{ID: "send", UUID: dispatchUUID}, JournalAttempt{ID: "other", UUID: otherUUID}
	take := func(a JournalAttempt, evidence string) JournalRecord {
		return JournalRecord{Kind: JournalTake, ID: a.ID, UUID: a.UUID, Evidence: evidence}
	}
	settled := func(a JournalAttempt) JournalRecord {
		return JournalRecord{Kind: JournalAck, ID: a.ID, UUID: a.UUID, Of: JournalAckSettled}
	}
	unsaved := &takenReport{Reason: takenRowUnsaved}
	b.reportIncomplete(restarted, takenReport{Reason: takenTurnIncomplete, ToolRecord: takenToolsUnknown})
	for _, step := range []struct {
		name    string
		records []JournalRecord
		want    *takenReport
	}{
		{name: "a take by its echo", records: []JournalRecord{take(echoed, JournalEvidenceEcho)}, want: unsaved},
		{name: "a newer take by its row", records: []JournalRecord{take(echoed, JournalEvidenceRow)}},
		{name: "a newer take by a result", records: []JournalRecord{take(echoed, JournalEvidenceResult)}, want: unsaved},
		{name: "its settled line acknowledged", records: []JournalRecord{settled(echoed), settled(restarted)}},
	} {
		b.indexTakes(step.records)
		if got := b.takenOf(echoed); !reflect.DeepEqual(got, step.want) {
			t.Fatalf("after %s, takenOf the take is %+v, want %+v", step.name, got, step.want)
		}
	}
	if got := b.takenOf(restarted); got != nil {
		t.Fatalf("takenOf a reported take whose settled line is acknowledged is %+v, want none", got)
	}
}

// Evidence other than its row, an echo or a result naming it alone, that proves the take of an
// attempt recorded unsynced already is journaled with the late take record that owes its client a
// taken line, in the same batch, so the line is owed once that evidence is durable. A take on its
// row, and evidence of an attempt not recorded unsynced, whose transcript_unread answer or line
// has not gone out, owe none. A bridge that journals the evidence alone owes its client nothing,
// and the client never hears of the take.
func TestEvidenceAfterItsAttemptWasRecordedUnsyncedOwesATakenLine(t *testing.T) {
	b := &bridge{}
	d := delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", receipts: true}
	kinds := func(evidence string) []JournalKind {
		var kinds []JournalKind
		for _, r := range b.takeRecords(d, evidence) {
			if r.ID != d.id || r.UUID != d.uuid {
				t.Fatalf("the records of a take on its %s name another attempt: %+v", evidence, r)
			}
			kinds = append(kinds, r.Kind)
		}
		return kinds
	}
	take, late := []JournalKind{JournalTake}, []JournalKind{JournalTake, JournalLateTake}
	if got := kinds(JournalEvidenceEcho); !slices.Equal(got, take) {
		t.Fatalf("the echo of a take not recorded unsynced is journaled as %v, want %v", got, take)
	}
	b.stateOf(JournalAttempt{ID: d.id, UUID: d.uuid}).unsynced = true
	for evidence, want := range map[string][]JournalKind{JournalEvidenceRow: take, JournalEvidenceEcho: late, JournalEvidenceResult: late} {
		if got := kinds(evidence); !slices.Equal(got, want) {
			t.Fatalf("a take on its %s, recorded unsynced already, is journaled as %v, want %v", evidence, got, want)
		}
	}
}

// lateRecords are the records of a take of the marked person's Send id, whose attempt is
// attempt-<id> as journalRow names it, on its row, recorded unsynced at its bound, and then proved
// by its echo (takeRecords).
func lateRecords(id string) []JournalRecord {
	a := JournalAttempt{ID: id, UUID: "attempt-" + id}
	return []JournalRecord{
		journalCapable(id), journalRow(JournalOwed, id),
		{Kind: JournalTake, ID: a.ID, UUID: a.UUID, Evidence: JournalEvidenceRow, RowFound: true},
		{Kind: JournalUnsynced, ID: a.ID, UUID: a.UUID, Reason: unsyncedReason},
		{Kind: JournalTake, ID: a.ID, UUID: a.UUID, Evidence: JournalEvidenceEcho},
		journalRow(JournalLateTake, id),
	}
}

// unsyncedReason is why the take of lateRecords and lateTakeBridge is unsynced: its bound.
var unsyncedReason = fmt.Sprintf("no sync of the transcript covered its row within %v of its take", unreadBound)

// The journal owes the taken line of a late take record until an ack of that line, also after a
// restart, whatever ack its attempt's transcript_unread line gets: that line can have gone out
// before the take, and its ack says nothing of the report. An ack of the attempt's settled line
// retires the taken line too, since the written receipt its client posts there replaces the taken
// one. A journal that retires both lines at either ack loses the report where the
// transcript_unread line's ack comes after the take; one that owes no taken line sends none.
func TestTheJournalOwesATakenLineUntilItsAckOrTheSettledLinesAck(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	journalAppend(t, j, slices.Concat(lateRecords("taken"), lateRecords("written"))...)
	line := func(id, of string) JournalReceipt {
		r := JournalReceipt{Attempt: JournalAttempt{ID: id, UUID: "attempt-" + id}, Of: of}
		if of == JournalAckUnsynced {
			r.Reason = unsyncedReason
		}
		return r
	}
	owes := func(what string, want ...JournalReceipt) {
		t.Helper()
		if got := j.Receipts(); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s, the journal owes %+v, want %+v", what, got, want)
		}
	}
	all := []JournalReceipt{
		line("taken", JournalAckSettled), line("taken", JournalAckUnsynced), line("taken", JournalAckTaken),
		line("written", JournalAckSettled), line("written", JournalAckUnsynced), line("written", JournalAckTaken),
	}
	owes("with no ack", all...)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	owes("after a restart", all...)
	journalAppend(t, j, journalAck("taken", JournalAckUnsynced), journalAck("written", JournalAckUnsynced))
	owes("once the transcript_unread lines are acknowledged",
		line("taken", JournalAckSettled), line("taken", JournalAckTaken), line("written", JournalAckSettled), line("written", JournalAckTaken))
	journalAppend(t, j, journalAck("taken", JournalAckTaken), journalAck("written", JournalAckSettled))
	owes("once one taken line and the other's settled line are acknowledged", line("taken", JournalAckSettled))
}

// lateTakeBridge is a bridge with no loop whose journal holds, durable, the take of the marked
// person's Send "send" on its row, recorded unsynced at its bound, and then proved by its echo with
// the late take record that owes its client a taken line; a read has found its row, which waits
// for its sync. It has no receipts connection yet.
func lateTakeBridge(t *testing.T) *bridge {
	t.Helper()
	b, _ := identityWriter(t)
	b.rows.pending = map[string]pendingRow{dispatchUUID: {}}
	send := delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", receipts: true}
	b.record(&journalOp{records: []JournalRecord{
		owedSettled(send),
		{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceRow, RowFound: true},
		{Kind: JournalUnsynced, ID: "send", UUID: dispatchUUID, Reason: unsyncedReason},
		{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho},
		{Kind: JournalLateTake, ID: "send", UUID: dispatchUUID},
	}, durable: func() {}, unwritable: keepTrying})
	settleAll(t, b)
	return b
}

// settleAll takes the end of each append the journal makes, until none is in flight.
func settleAll(t *testing.T, b *bridge) {
	t.Helper()
	for b.journalFlight != nil {
		settleJournal(t, b)
	}
}

// receiptsReader is a receipts connection of b's whose opening line lists reads.
func receiptsReader(b *bridge, id string, reads ...string) *receiptsWatch {
	w := newReceiptsWatch(id)
	w.unsynced, w.taken = slices.Contains(reads, JournalAckUnsynced), slices.Contains(reads, JournalAckTaken)
	if b.receiptConns == nil {
		b.receiptConns = make(map[*receiptsWatch]struct{})
	}
	b.receiptConns[w] = struct{}{}
	return w
}

// sentLines is each line the bridge has handed w's writer since the last call, in order.
func sentLines(w *receiptsWatch) []receiptLine {
	var lines []receiptLine
	for {
		select {
		case line := <-w.lines:
			lines = append(lines, line)
		default:
			return lines
		}
	}
}

// acknowledgedLine has b journal its client's ack of the line of kind of of the Send "send", and
// takes the append's end.
func acknowledgedLine(t *testing.T, b *bridge, of string) {
	t.Helper()
	b.acknowledged(receiptAck{ID: "send", UUID: dispatchUUID, Of: of})
	settleAll(t, b)
}

// A late take's taken line goes once to each receipts connection whose opening line lists taken,
// with the report row_unsaved, after the Send's transcript_unread line, which carries that report
// too, so the client reads no cannot-tell ahead of it; a connection that lists transcript_unread
// alone, as a client that predates the taken line opens, gets that report on the transcript_unread
// line and no taken line, and one that lists neither gets no line. The taken line stays owed once
// the transcript_unread line is acknowledged, and a new connection then gets it alone, until its
// own ack. A bridge that sends no taken line, sends it to every connection or again on one, or
// sends the transcript_unread line with no report ahead of it fails.
func TestATakenLineGoesOnceToEachReceiptsConnectionThatReadsIt(t *testing.T) {
	b := lateTakeBridge(t)
	both := receiptsReader(b, "both", JournalAckUnsynced, JournalAckTaken)
	unread := receiptsReader(b, "unread", JournalAckUnsynced)
	none := receiptsReader(b, "none")
	b.publishReceipts()
	b.publishReceipts()
	unsaved := &takenReport{Reason: takenRowUnsaved}
	unreadLine := receiptLine{Kind: JournalAckUnsynced, ID: "send", UUID: dispatchUUID, Error: unsyncedReason}
	takenLine := receiptLine{Kind: JournalAckTaken, ID: "send", UUID: dispatchUUID, Taken: unsaved}
	reported := unreadLine
	reported.Taken = unsaved
	for _, c := range []struct {
		w    *receiptsWatch
		want []receiptLine
	}{
		{w: both, want: []receiptLine{reported, takenLine}},
		{w: unread, want: []receiptLine{reported}},
		{w: none},
	} {
		if got := sentLines(c.w); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("the connection %s was sent %+v, want %+v", c.w.id, got, c.want)
		}
	}
	acknowledgedLine(t, b, JournalAckUnsynced)
	again := receiptsReader(b, "after the transcript_unread ack", JournalAckUnsynced, JournalAckTaken)
	b.publishReceipts()
	if got := sentLines(again); !reflect.DeepEqual(got, []receiptLine{takenLine}) {
		t.Fatalf("a connection opened once the transcript_unread line was acknowledged was sent %+v, want the taken line alone", got)
	}
	acknowledgedLine(t, b, JournalAckTaken)
	after := receiptsReader(b, "after the taken ack", JournalAckUnsynced, JournalAckTaken)
	b.publishReceipts()
	if got := slices.Concat(sentLines(both), sentLines(unread), sentLines(none), sentLines(again), sentLines(after)); len(got) != 0 {
		t.Fatalf("once the taken line was acknowledged, the connections were sent %+v, want nothing", got)
	}
}

// The transcript_unread line of an attempt whose journal owes a taken line carries the report
// row_unsaved also where a newer take of the attempt rests on its row alone, which no report names
// (takenOf): the late take's echo or result still proves the take, and a line with no report reads
// as the cannot-tell. A bridge that sends that line with no report has its client post the
// cannot-tell ahead of the taken line.
func TestATranscriptUnreadLineOfAnAttemptOwedATakenLineCarriesAReport(t *testing.T) {
	b := lateTakeBridge(t)
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceRow, RowFound: true}},
		durable: func() {}, unwritable: keepTrying})
	settleAll(t, b)
	if got := b.takenOf(JournalAttempt{ID: "send", UUID: dispatchUUID}); got != nil {
		t.Fatalf("a newer take on the attempt's row left the report %+v, want none", got)
	}
	both := receiptsReader(b, "both", JournalAckUnsynced, JournalAckTaken)
	unread := receiptsReader(b, "unread", JournalAckUnsynced)
	b.publishReceipts()
	unsaved := &takenReport{Reason: takenRowUnsaved}
	reported := receiptLine{Kind: JournalAckUnsynced, ID: "send", UUID: dispatchUUID, Error: unsyncedReason, Taken: unsaved}
	for _, c := range []struct {
		w    *receiptsWatch
		want []receiptLine
	}{
		{w: both, want: []receiptLine{reported, {Kind: JournalAckTaken, ID: "send", UUID: dispatchUUID, Taken: unsaved}}},
		{w: unread, want: []receiptLine{reported}},
	} {
		if got := sentLines(c.w); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("the connection %s was sent %+v, want %+v", c.w.id, got, c.want)
		}
	}
}

// Once a sync covers the row of a late take whose taken line went out, each receipts connection
// gets one settled line and no second report: a connection that had the taken line, and one that
// opens after the sync, which gets the settled line alone though the taken line is not
// acknowledged, since the written receipt its client posts there replaces the taken one. The ack
// of that settled line retires the taken line. A bridge that reports the take again on the row's
// sync, or sends the taken line beside or after the settled line, fails.
func TestNoTakenLineGoesOutOnceTheSettledLineOfItsRowDoes(t *testing.T) {
	b := lateTakeBridge(t)
	taking := receiptsReader(b, "taking", JournalAckUnsynced, JournalAckTaken)
	b.publishReceipts()
	if got := sentLines(taking); len(got) != 2 || got[0].Kind != JournalAckUnsynced || got[1].Kind != JournalAckTaken {
		t.Fatalf("before the row's sync the connection was sent %+v, want the transcript_unread line and then the taken line", got)
	}
	acknowledgedLine(t, b, JournalAckUnsynced)
	b.rows.pending, b.rows.rows = nil, map[string]struct{}{dispatchUUID: {}}
	fresh := receiptsReader(b, "after the sync", JournalAckUnsynced, JournalAckTaken)
	b.publishReceipts()
	settled := receiptLine{Kind: JournalAckSettled, ID: "send", UUID: dispatchUUID}
	for _, w := range []*receiptsWatch{taking, fresh} {
		if got := sentLines(w); !reflect.DeepEqual(got, []receiptLine{settled}) {
			t.Fatalf("once a sync covered the row, the connection %s was sent %+v, want the settled line alone", w.id, got)
		}
	}
	acknowledgedLine(t, b, JournalAckSettled)
	if got := b.journal.Receipts(); len(got) != 0 {
		t.Fatalf("once the settled line was acknowledged, the journal owes %+v, want nothing", got)
	}
	if got := slices.Concat(sentLines(taking), sentLines(fresh)); len(got) != 0 {
		t.Fatalf("after the settled line's ack the connections were sent %+v, want nothing", got)
	}
}
