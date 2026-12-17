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

// BlockerLeftDoneAfter is when the first issue event of events past seq moved the issue from done.
func BlockerLeftDoneAfter(events []json.RawMessage, seq int64) (time.Time, bool, error) {
	var at string
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return time.Time{}, false, err
		}
		if event.Seq > seq && at == "done" && event.Status != "done" {
			if event.CreatedAt.IsZero() {
				return time.Time{}, false, fmt.Errorf("the move from done at sequence %d names no time", event.Seq)
			}
			return event.CreatedAt, true, nil
		}
		at = event.Status
	}
	return time.Time{}, false, nil
}

// HistoricalPullRequestLinks reads the complete links field of the last issue event at the cut.
// Missing or malformed fields are unknown, not an empty historical set.
func HistoricalPullRequestLinks(events []json.RawMessage, seq int64) ([]PullRequestLink, bool) {
	return NewPullRequestLinkHistory(events).At(seq)
}

// PullRequestLinkHistory is the links field of each issue event of an event log, decoded once, so
// a reader that asks the links at many sequences of one log decodes it once (At).
type PullRequestLinkHistory struct {
	steps []linkStep
	// broken is the sequence from which every answer is unknown: the log holds an event that does
	// not decode, or an issue event whose payload does not, which a scan to that sequence reaches.
	broken    int64
	hasBroken bool
}

// linkStep is the links an issue event at seq set, and whether they are known.
type linkStep struct {
	seq   int64
	links []PullRequestLink
	known bool
}

// NewPullRequestLinkHistory decodes events, a log in sequence order, once.
func NewPullRequestLinkHistory(events []json.RawMessage) PullRequestLinkHistory {
	var history PullRequestLinkHistory
	var previous int64
	for _, raw := range events {
		var event EventLogEntry
		if json.Unmarshal(raw, &event) != nil {
			history.broken, history.hasBroken = previous, true
			return history
		}
		previous = event.Seq
		if !IsIssueEvent(event.Type) {
			continue
		}
		var payload struct {
			ExternalLinks json.RawMessage `json:"external_links"`
		}
		if !isJSONObject(event.Payload) || json.Unmarshal(event.Payload, &payload) != nil {
			history.broken, history.hasBroken = event.Seq, true
			return history
		}
		var unread []string
		links, known := issueEventLinks(payload.ExternalLinks, &unread)
		history.steps = append(history.steps, linkStep{seq: event.Seq, links: links, known: known && len(unread) == 0})
	}
	return history
}

// At is the complete links field of the last issue event at or before seq, and whether it is
// known: unknown where no issue event precedes seq, where that event's field is incomplete, and
// where the log breaks at or before seq.
func (h PullRequestLinkHistory) At(seq int64) ([]PullRequestLink, bool) {
	if h.hasBroken && seq >= h.broken {
		return nil, false
	}
	var links []PullRequestLink
	known := false
	for _, step := range h.steps {
		if step.seq > seq {
			break
		}
		links, known = step.links, step.known
	}
	return links, known
}
