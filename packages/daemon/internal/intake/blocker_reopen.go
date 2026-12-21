package intake

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// BlockerReopenedAt returns the latest move out of done in a complete Dispatch event log up to
// the issue snapshot. A zero time proves the issue has not reopened, only if the read succeeded.
func BlockerReopenedAt(events []json.RawMessage, issue string, seq int64, status string) (time.Time, error) {
	var last dispatchEvent
	if len(events) == 0 || json.Unmarshal(events[len(events)-1], &last) != nil || last.IssueKey != issue || last.Seq < seq {
		return time.Time{}, fmt.Errorf("the event log of %s is incomplete through sequence %d", issue, seq)
	}
	var at string
	var reopened time.Time
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return time.Time{}, err
		}
		if event.Seq > seq {
			break
		}
		if event.Status == "" || at == "" && event.Type != "issue.created" {
			return time.Time{}, fmt.Errorf("incomplete issue event at sequence %d", event.Seq)
		}
		if at == record.DoneStatus && event.Status != record.DoneStatus {
			if event.CreatedAt.IsZero() {
				return time.Time{}, fmt.Errorf("the reopen at sequence %d has no time", event.Seq)
			}
			reopened = event.CreatedAt.UTC()
		}
		at = event.Status
	}
	if at == "" || at != status {
		return time.Time{}, fmt.Errorf("the log leaves %s in %q at sequence %d, not %q", issue, at, seq, status)
	}
	return reopened, nil
}
