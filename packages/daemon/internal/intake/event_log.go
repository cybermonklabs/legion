package intake

import (
	"encoding/json"
	"fmt"
	"iter"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

type issueEvent struct {
	Seq       int64
	Type      string
	ActorKind string
	Status    string
	Labels    []string
}

type eventBounds struct {
	after, upTo int64
}

func walkIssueEvents(events []json.RawMessage) iter.Seq2[issueEvent, error] {
	return walkIssueEventsWhere(events, nil)
}

func walkIssueEventsWhere(events []json.RawMessage, bounds *eventBounds) iter.Seq2[issueEvent, error] {
	return func(yield func(issueEvent, error) bool) {
		for i, raw := range events {
			var head struct {
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(raw, &head); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if bounds != nil && head.Seq <= bounds.after {
				continue
			}
			if bounds != nil && head.Seq > bounds.upTo {
				return
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: head.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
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
