package claudebridge

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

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

var unsyncedReason = fmt.Sprintf("no sync of the transcript covered its row within %v of its take", unreadBound)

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

func settleAll(t *testing.T, b *bridge) {
	t.Helper()
	for b.journalFlight != nil {
		settleJournal(t, b)
	}
}

func receiptsReader(b *bridge, id string, reads ...string) *receiptsWatch {
	w := newReceiptsWatch(id)
	w.unsynced, w.taken = slices.Contains(reads, JournalAckUnsynced), slices.Contains(reads, JournalAckTaken)
	if b.receiptConns == nil {
		b.receiptConns = make(map[*receiptsWatch]struct{})
	}
	b.receiptConns[w] = struct{}{}
	return w
}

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

func acknowledgedLine(t *testing.T, b *bridge, of string) {
	t.Helper()
	b.acknowledged(receiptAck{ID: "send", UUID: dispatchUUID, Of: of})
	settleAll(t, b)
}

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
