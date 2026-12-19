package intake

import (
	"encoding/json"
	"fmt"
	"time"
)

// BlockerReopenedAt is when events, an issue's Dispatch event log as dispatch.Client.EventsAfter
// serves it from sequence 0, oldest first, last moved the issue from done to another status at or
// below seq, the sequence of a read of the issue that showed it in status; zero where it never did.
// A merge of a blocker's work made before that moment counts for nothing (record.BlockerMerge). A
// log that ends before seq, one whose issue events leave the issue in another status than status
// at seq, one whose reopen names no time, and one walkIssueEvents cannot read are refused: none of
// them can say when the last reopen before the read came.
func BlockerReopenedAt(events []json.RawMessage, seq int64, status string) (time.Time, error) {
	return BlockerReopenedSince(events, seq, status, "", time.Time{})
}

// BlockerReopenedSince starts from a previously established status and reopen time. An empty
// previous status requires the complete history, as BlockerReopenedAt does.
func BlockerReopenedSince(events []json.RawMessage, seq int64, status, previousStatus string, previousReopened time.Time) (time.Time, error) {
	var last struct {
		Seq int64 `json:"seq"`
	}
	if len(events) > 0 {
		_ = json.Unmarshal(events[len(events)-1], &last)
	}
	if last.Seq < seq {
		return time.Time{}, fmt.Errorf("the event log ends at sequence %d, before the read at %d", last.Seq, seq)
	}
	reopened := previousReopened
	at, known := previousStatus, previousStatus != ""
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return time.Time{}, err
		}
		if event.Seq > seq {
			break
		}
		if known && at == "done" && event.Status != "done" {
			if event.CreatedAt.IsZero() {
				return time.Time{}, fmt.Errorf("the reopen at sequence %d names no time", event.Seq)
			}
			reopened = event.CreatedAt
		}
		at, known = event.Status, true
	}
	if !known || at != status {
		return time.Time{}, fmt.Errorf("the event log leaves the issue at %q at sequence %d, where the read showed %q", at, seq, status)
	}
	return reopened, nil
}
