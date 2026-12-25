package claudebridge

import (
	"slices"
	"unicode/utf8"
)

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

func (b *bridge) takenOf(a JournalAttempt) *takenReport {
	if r, ok := b.takenReports[a]; ok {
		return &r
	}
	if e := b.takeEvidence[a]; e == JournalEvidenceEcho || e == JournalEvidenceResult {
		return &takenReport{Reason: takenRowUnsaved}
	}
	return nil
}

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
