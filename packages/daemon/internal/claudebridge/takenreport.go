package claudebridge

import (
	"slices"
	"unicode/utf8"
)

// takenReport is what the bridge tells a client of a take whose transcript record is missing, on
// the take's cannot-tell answer (InboxAnswer.Taken), on its transcript_unread receipts line
// (receiptLine.Taken), and on the taken line of a take proved after that answer or line
// (JournalLateTake). Its client posts it to Dispatch as the attempt's taken receipt in place of,
// or over, the cannot-tell reply, so the person reads that the session took the Send, in
// Dispatch's words for Reason. Dispatch's DeliveryTake has the same fields.
//
//   - row_unsaved: evidence other than the take's row, an echo or a result naming the Send alone,
//     proves the take, and no sync of the transcript covers its row.
//   - turn_incomplete: a restart found the take with its row missing, where replay is barred.
//     ToolRecord says what its turn's output records hold: named, the tool requests in Tools;
//     none, where the capture in force had started durably before the handover and recorded no
//     response after it; unknown otherwise, where the session may have started tools the bridge
//     could not record. TurnEnded is a turn that reached its own result with no Stop's interrupt
//     aborting it, and HistoryLost a take whose rows the restart's read did not find.
type takenReport struct {
	Reason      string   `json:"reason"`
	Tools       []string `json:"tools,omitempty"`
	ToolRecord  string   `json:"tool_record,omitempty"`
	TurnEnded   bool     `json:"turn_ended,omitempty"`
	HistoryLost bool     `json:"history_lost,omitempty"`
}

const (
	takenRowUnsaved     = "row_unsaved"
	takenTurnIncomplete = "turn_incomplete"
	takenToolsNamed     = "named"
	takenToolsNone      = "none"
	takenToolsUnknown   = "unknown"
)

// reportIncomplete keeps r, what this start's recovery found of the take of a, a take it found with
// its row missing, for the take's cannot-tell answer and line (takenOf). Each name of Tools is cut
// to takenToolNameMaxBytes at a character's start, and Tools is deduplicated in its order and cut
// to takenToolNamesMax.
func (b *bridge) reportIncomplete(a JournalAttempt, r takenReport) {
	var tools []string
	for _, name := range r.Tools {
		if len(name) > takenToolNameMaxBytes {
			cut := takenToolNameMaxBytes
			for cut > 0 && !utf8.RuneStart(name[cut]) {
				cut--
			}
			name = name[:cut]
		}
		if name != "" && !slices.Contains(tools, name) && len(tools) < takenToolNamesMax {
			tools = append(tools, name)
		}
	}
	r.Tools = tools
	if b.takenReports == nil {
		b.takenReports = make(map[JournalAttempt]takenReport)
	}
	b.takenReports[a] = r
}

// takenOf is what a's cannot-tell answer or line tells its client of its take: the report this
// start's recovery made of it (reportIncomplete), else row_unsaved where the newest take record of
// a rests on an echo or a result (indexTakes), and nil where only its row would prove it.
func (b *bridge) takenOf(a JournalAttempt) *takenReport {
	if r, ok := b.takenReports[a]; ok {
		return &r
	}
	if e := b.takeEvidence[a]; e == JournalEvidenceEcho || e == JournalEvidenceResult {
		return &takenReport{Reason: takenRowUnsaved}
	}
	return nil
}

// indexTakes keeps, of the durable records given, the evidence of each attempt's newest take
// (takenOf), and forgets an attempt once its settled line is acknowledged: its take is then
// written, and the journal's rewrite drops its records.
func (b *bridge) indexTakes(records []JournalRecord) {
	for _, r := range records {
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		switch {
		case r.Kind == JournalTake:
			if b.takeEvidence == nil {
				b.takeEvidence = make(map[JournalAttempt]string)
			}
			b.takeEvidence[a] = r.Evidence
		case r.Kind == JournalAck && r.Of == JournalAckSettled:
			delete(b.takeEvidence, a)
			delete(b.takenReports, a)
		}
	}
}
