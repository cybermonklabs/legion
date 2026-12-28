package daemon

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// storedEventsPage answers Dispatch's events page of issue after the sequence `after` from the raw
// events a test board stores, as Dispatch serves them: the issue's later events in sequence order,
// Last at the newest sequence served (after itself where none is later), and no further page. A
// board that stores no event at a sequence answers a gap there, which the reader refuses as history
// it cannot read.
func storedEventsPage(issue string, after int64, stored []json.RawMessage) (dispatch.EventPage, error) {
	type served struct {
		seq int64
		raw json.RawMessage
	}
	var later []served
	for _, raw := range stored {
		var head struct {
			IssueKey string `json:"issue_key"`
			Seq      int64  `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, fmt.Errorf("decode a stored event of the test board: %w", err)
		}
		if head.IssueKey == issue && head.Seq > after {
			later = append(later, served{seq: head.Seq, raw: raw})
		}
	}
	slices.SortFunc(later, func(a, b served) int { return int(a.seq - b.seq) })
	page := dispatch.EventPage{Last: after}
	for _, event := range later {
		page.Events = append(page.Events, event.raw)
		page.Last = event.seq
	}
	return page, nil
}
