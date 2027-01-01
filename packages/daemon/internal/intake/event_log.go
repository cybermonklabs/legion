package intake

import (
	"encoding/json"
	"fmt"
	"iter"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type issueEvent struct {
	Seq           int64
	Type          string
	ActorKind     string
	Status        string
	Labels        []string
	TodoAfterStop int64
}

type historyEvent struct {
	dispatchEvent
	project string
}

func decodeHistoryEventThrough(raw json.RawMessage, through int64) (historyEvent, bool, error) {
	seq, err := dispatch.EventSequence(raw)
	if err != nil || seq > through {
		return historyEvent{}, false, err
	}
	event, err := decodeHistoryEventAt(raw, seq)
	return event, err == nil, err
}

func decodeHistoryEventAt(raw json.RawMessage, seq int64) (historyEvent, error) {
	event, err := decodeDispatchEventAt(raw, seq)
	if err != nil {
		return historyEvent{}, err
	}
	member, err := dispatch.EventMember(raw, "project")
	if err != nil {
		return historyEvent{}, err
	}
	var project string
	if member != nil {
		if err := json.Unmarshal(member, &project); err != nil || project == "" {
			return historyEvent{}, fmt.Errorf("Dispatch event project must be a nonempty string")
		}
	}
	return historyEvent{dispatchEvent: event, project: project}, nil
}

type eventBounds struct {
	after, upTo int64
}

func walkIssueEvents(events []json.RawMessage) iter.Seq2[issueEvent, error] {
	return walkIssueEventsWhere(events, nil)
}

func walkIssueEventsWhere(events []json.RawMessage, bounds *eventBounds) iter.Seq2[issueEvent, error] {
	return walkIssueHistoryWhere(events, bounds, false)
}

func walkIssueStatusHistory(events []json.RawMessage, through int64, includeStops bool) iter.Seq2[issueEvent, error] {
	return walkIssueHistoryWhere(events, &eventBounds{upTo: through}, includeStops)
}

func walkIssueHistoryWhere(events []json.RawMessage, bounds *eventBounds, includeStops bool) iter.Seq2[issueEvent, error] {
	return func(yield func(issueEvent, error) bool) {
		for i, raw := range events {
			seq, err := dispatch.EventSequence(raw)
			if err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if bounds != nil && seq <= bounds.after {
				continue
			}
			if bounds != nil && seq > bounds.upTo {
				return
			}
			event, err := decodeHistoryEventAt(raw, seq)
			if err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)})
				return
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
				Status        string   `json:"status"`
				Labels        []string `json:"labels"`
				TodoAfterStop int64    `json:"todo_after_stop"`
			}
			if err := json.Unmarshal(event.Payload, &issue); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
					Err: fmt.Errorf("decode Dispatch issue payload of event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if !yield(issueEvent{Seq: event.Seq, Type: event.Type, ActorKind: event.Actor.Kind, Status: issue.Status, Labels: issue.Labels,
				TodoAfterStop: event.personTodoAfterStop(issue.Status, issue.TodoAfterStop)}, nil) {
				return
			}
		}
	}
}

// HandoverStopSequence finds a stop that still holds at the issue revision a handover read.
// A move between parked statuses, or a park before the first legion label, does not stop a Legion root.
func HandoverStopSequence(events []json.RawMessage, through int64) (int64, error) {
	stop, resumedAt, err := LastHandoverStop(events, through)
	if resumedAt != 0 {
		return 0, err
	}
	return stop, err
}

// LastHandoverStop returns the latest stop and the person's Todo that ended it, if any.
func LastHandoverStop(events []json.RawMessage, through int64) (stop, resumedAt int64, err error) {
	var previous issueEvent
	for event, err := range walkIssueStatusHistory(events, through, true) {
		if err != nil {
			return 0, 0, err
		}
		if event.Type == StopReachedEventType {
			stop, resumedAt = event.Seq, 0
			continue
		}
		wasLabelled := dispatch.CarriesLegionLabel(previous.Labels)
		labelled := dispatch.CarriesLegionLabel(event.Labels)
		moved := previous.Status != "" && event.Status != previous.Status
		switch {
		case wasLabelled && !labelled,
			moved && (wasLabelled || labelled) && !TaskIssueParked(previous.Status) && TaskIssueParked(event.Status):
			stop, resumedAt = event.Seq, 0
		case stop != 0 && resumedAt == 0 && labelled && (moved || event.TodoAfterStop >= stop) && event.Status == "todo" && event.ActorKind == "user":
			resumedAt = event.Seq
		}
		previous = event
	}
	return stop, resumedAt, nil
}

// LatestArtifactReviewThrough returns the document's last review and its later events through the captured revision.
func LatestArtifactReviewThrough(project, key, artifactID string, events []json.RawMessage, through int64) (DispatchArtifact, []json.RawMessage, error) {
	end := len(events)
	for i := len(events) - 1; i >= 0; i-- {
		event, within, err := decodeHistoryEventThrough(events[i], through)
		if err != nil {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if !within {
			end = i
			continue
		}
		if event.Type != "artifact.approved" && event.Type != "artifact.changes_requested" {
			continue
		}
		if event.project != "" && event.project != project {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
				Err: fmt.Errorf("Dispatch review project %q disagrees with issue project %q", event.project, project)}
		}
		if !projectIssueKey(key, project) {
			return DispatchArtifact{}, nil, nil
		}
		decoded, err := decodeDispatchIssueEnvelope(key, event.dispatchEvent)
		if err != nil {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: err}
		}
		if review, ok := decoded.fact.(DispatchArtifact); ok && review.ArtifactID == artifactID {
			return review, events[i+1 : end], nil
		}
	}
	return DispatchArtifact{}, nil, nil
}
