package intake

import (
	"encoding/json"
	"fmt"
	"iter"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type issueEvent struct {
	Seq       int64
	Type      string
	ActorKind string
	Status    string
	Labels    []string
}

func walkIssueEvents(events []json.RawMessage) iter.Seq2[issueEvent, error] {
	return walkIssueEventsWhere(events, nil, false)
}

func walkIssueStatusHistory(events []json.RawMessage, includeStops bool) iter.Seq2[issueEvent, error] {
	return walkIssueEventsWhere(events, nil, includeStops)
}

func walkIssueEventsWhere(events []json.RawMessage, keep func(seq int64) bool, includeStops bool) iter.Seq2[issueEvent, error] {
	return func(yield func(issueEvent, error) bool) {
		for i, raw := range events {
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if keep != nil && !keep(event.Seq) {
				continue
			}
			if includeStops && event.Type == StopReachedEventType {
				if !yield(issueEvent{Seq: event.Seq, Type: event.Type}, nil) {
					return
				}
				continue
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
				Status string   `json:"status"`
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(event.Payload, &issue); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
					Err: fmt.Errorf("decode Dispatch issue payload of event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if !yield(issueEvent{Seq: event.Seq, Type: event.Type, ActorKind: event.Actor.Kind, Status: issue.Status, Labels: issue.Labels}, nil) {
				return
			}
		}
	}
}

// HandoverStopSequence finds a stop that still holds at the issue revision a handover read.
// A park before the first legion label does not stop a Legion root.
func HandoverStopSequence(events []json.RawMessage, through int64) (int64, error) {
	var stop int64
	var previous issueEvent
	for event, err := range walkIssueStatusHistory(events, true) {
		if err != nil {
			return 0, err
		}
		if event.Seq > through {
			break
		}
		if event.Type == StopReachedEventType {
			stop = event.Seq
			continue
		}
		wasLabelled := dispatch.CarriesLegionLabel(previous.Labels)
		labelled := dispatch.CarriesLegionLabel(event.Labels)
		moved := previous.Status != "" && event.Status != previous.Status
		switch {
		case wasLabelled && !labelled, moved && (wasLabelled || labelled) && taskIssueParked(event.Status):
			stop = event.Seq
		case moved && event.Status == "todo" && event.ActorKind == "user":
			stop = 0
		}
		previous = event
	}
	return stop, nil
}
