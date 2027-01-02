package intake

import (
	"encoding/json"
	"fmt"
	"iter"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type issueEvent struct {
	Seq       int64
	Type      string
	ActorKind string
	Status    string
	Labels    []string
	Changed   []string
	LabelMove string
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
				Status    string   `json:"status"`
				Labels    []string `json:"labels"`
				Changed   []string `json:"changed"`
				LabelMove string   `json:"legion_label_change"`
			}
			if err := json.Unmarshal(event.Payload, &issue); err != nil {
				yield(issueEvent{}, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq,
					Err: fmt.Errorf("decode Dispatch issue payload of event %d of %d: %w", i+1, len(events), err)})
				return
			}
			if !yield(issueEvent{Seq: event.Seq, Type: event.Type, ActorKind: event.Actor.Kind, Status: issue.Status, Labels: issue.Labels,
				Changed: issue.Changed, LabelMove: issue.LabelMove}, nil) {
				return
			}
		}
	}
}

// LatestArtifactReviewThrough returns the document's last review and the events after it through the captured revision.
func LatestArtifactReviewThrough(project, key, artifactID string, events []json.RawMessage, through int64) (DispatchArtifact, []json.RawMessage, error) {
	end := len(events)
	for i, raw := range events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Err: err}
		}
		if head.Seq > through {
			end = i
			break
		}
	}
	for i := end - 1; i >= 0; i-- {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(events[i], &head); err != nil {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Err: err}
		}
		if head.Type != "artifact.approved" && head.Type != "artifact.changes_requested" {
			continue
		}
		fact, _, err := DecodeDispatchEvent(project, key, events[i])
		if err != nil {
			return DispatchArtifact{}, nil, &dispatch.EventLogError{Event: i + 1, Err: err}
		}
		if review, ok := fact.(DispatchArtifact); ok && review.ArtifactID == artifactID {
			return review, events[i+1 : end], nil
		}
	}
	return DispatchArtifact{}, nil, nil
}

// HandoverStopAt identifies the latest labelled park or label removal still holding the root.
func HandoverStopAt(events []json.RawMessage, through int64) (int64, error) {
	var labelStop int64
	for event, err := range walkIssueEventsWhere(events, &eventBounds{upTo: through}) {
		if err != nil {
			return 0, err
		}
		switch {
		case event.LabelMove == "removed":
			labelStop = event.Seq
		case event.ActorKind == "user" && event.Status == "todo" &&
			slices.Contains(event.Changed, "status") && dispatch.CarriesLegionLabel(event.Labels):
			labelStop = 0
		}
	}
	park, err := LabelledParkAt(events, through)
	return max(labelStop, park), err
}

// LabelledParkAt identifies a move from outside the parked statuses that stopped the labelled root.
func LabelledParkAt(events []json.RawMessage, through int64) (int64, error) {
	park, stored, err := NewestParkUpTo(events, "", through)
	if err != nil || park == nil || park.ManagingParentPark {
		return 0, err
	}
	for event, err := range walkIssueEvents([]json.RawMessage{stored}) {
		if err != nil {
			return 0, err
		}
		if dispatch.CarriesLegionLabel(event.Labels) {
			return park.Seq, nil
		}
	}
	return 0, nil
}
