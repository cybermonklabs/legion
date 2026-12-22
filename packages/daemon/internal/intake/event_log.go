package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// issueEvent is what walkIssueEvents gives of one issue event of an issue's Dispatch event log:
// its sequence, its type, the kind of its actor (`user`, `session` or `system`), and the issue's
// status and labels as the event leaves them.
type issueEvent struct {
	Seq            int64
	Type           string
	ActorKind      string
	Status         string
	PreviousStatus string
	Labels         []string
}

// walkIssueEvents gives each issue event of events, an issue's Dispatch event log as
// dispatch.Client.EventsAfter serves it from sequence 0, oldest first, in the log's order, and
// passes over every other event (a comment, a claim, a review). The issue events are the types
// the decoder reads an issue from (IsIssueEvent), so a type the decoder starts to read an issue
// from is given here too. An event that does not decode as a Dispatch event, or an issue event
// whose payload is no JSON object (missing, `null`, or not an object) or whose payload does not
// decode, is a *dispatch.EventLogError naming its place in the log, and the walk ends there: the
// live decoder refuses such an event too. A loop that stops early leaves the later events
// undecoded.
func walkIssueEvents(events []json.RawMessage) iter.Seq2[issueEvent, error] {
	return func(yield func(issueEvent, error) bool) {
		for i, raw := range events {
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if !IsIssueEvent(event.Type) {
				continue
			}
			if !isJSONObject(event.Payload) {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
					Err: fmt.Errorf("decode Dispatch issue payload of event %d of %d: the payload is not a JSON object", i+1, len(events))})
				return
			}
			var issue struct {
				Status         string   `json:"status"`
				PreviousStatus string   `json:"previous_status"`
				Labels         []string `json:"labels"`
			}
			if err := json.Unmarshal(event.Payload, &issue); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
					Err: fmt.Errorf("decode Dispatch issue payload of event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if !yield(issueEvent{Seq: event.Seq, Type: event.Type, ActorKind: event.Actor.Kind, Status: issue.Status,
				PreviousStatus: issue.PreviousStatus, Labels: issue.Labels}, nil) {
				return
			}
		}
	}
}

// StatusBeforeClose reads the named close when a queued set-back has no prior status.
// Only a close from an older Dispatch needs the preceding status history.
func StatusBeforeClose(ctx context.Context, client dispatch.Client, key string, closeSeq int64) (string, error) {
	if closeSeq <= 0 {
		return "", nil
	}
	page, err := client.EventsPage(ctx, key, closeSeq-1)
	if err != nil {
		return "", err
	}
	found := false
	for event, err := range walkIssueEvents(page.Events) {
		if err != nil {
			return "", err
		}
		if event.Seq < closeSeq {
			continue
		}
		found = event.Seq == closeSeq && event.Type == "issue.closed" && event.Status == "done"
		if found && event.PreviousStatus != "" {
			return event.PreviousStatus, nil
		}
		break
	}
	if !found {
		return "", nil
	}
	var after int64
	var prior string
	for {
		page, err := client.EventsPage(ctx, key, after)
		if err != nil {
			return "", err
		}
		for event, err := range walkIssueEvents(page.Events) {
			if err != nil {
				return "", err
			}
			if event.Seq >= closeSeq {
				if event.Seq == closeSeq && event.Type == "issue.closed" && event.Status == "done" {
					return prior, nil
				}
				return "", nil
			}
			if event.Status != "" {
				prior = event.Status
			}
		}
		if !page.More {
			return "", nil
		}
		after = page.Last
	}
}
