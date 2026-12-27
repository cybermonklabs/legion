package intake

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type StatusChange struct {
	Seq         int64
	Changed     bool
	Actor       dispatch.Actor
	DaemonActor bool
	WriteID     string
}

func (c StatusChange) Person() string {
	return personOf(c.Actor)
}

func personOf(actor dispatch.Actor) string {
	if actor.Person() && actor.ID != "" {
		return actor.ID
	}
	return ""
}

func StatusChangeOf(raw json.RawMessage) (StatusChange, error) {
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return StatusChange{}, fmt.Errorf("decode Dispatch event: %w", err)
	}
	change := StatusChange{Seq: event.Seq, Actor: dispatch.Actor(event.Actor), DaemonActor: event.daemonActor()}
	if event.Type != "issue.updated" && event.Type != "issue.closed" {
		return change, nil
	}
	var issue struct {
		Changed []string `json:"changed"`
		WriteID string   `json:"write_id"`
	}
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.WriteID = issue.WriteID
	change.Changed = statusChanged(event.Type, issue.Changed)
	return change, nil
}

func statusChanged(typ string, changed []string) bool {
	return typ == "issue.closed" || typ == "issue.updated" && slices.Contains(changed, "status")
}

func FirstStatusChange(events []json.RawMessage, byDaemon bool) (*StatusChange, error) {
	for _, raw := range events {
		change, err := StatusChangeOf(raw)
		if err != nil {
			return nil, err
		}
		if change.Changed && change.DaemonActor == byDaemon {
			return &change, nil
		}
	}
	return nil, nil
}

func NewestStatusChange(events []json.RawMessage, upTo int64) (*StatusChange, error) {
	var newest *StatusChange
	for i, raw := range events {
		change, err := StatusChangeOf(raw)
		if err != nil {
			var event struct {
				Seq int64 `json:"seq"`
			}
			_ = json.Unmarshal(raw, &event)
			if event.Seq > upTo {
				break
			}
			return nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if change.Seq > upTo {
			break
		}
		if change.Changed {
			newest = &change
		}
	}
	return newest, nil
}

// FirstPersonsStatusChangeTo answers the first status change to status among events, up to the
// sequence upTo, that a person made.
func FirstPersonsStatusChangeTo(events []json.RawMessage, upTo int64, status string) (*StatusChange, error) {
	for i, raw := range events {
		change, err := StatusChangeOf(raw)
		if err != nil {
			var event struct {
				Seq int64 `json:"seq"`
			}
			_ = json.Unmarshal(raw, &event)
			if event.Seq > upTo {
				return nil, nil
			}
			return nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if change.Seq > upTo {
			return nil, nil
		}
		if !change.Changed || change.Person() == "" {
			continue
		}
		var event struct {
			Payload struct {
				Status string `json:"status"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, &dispatch.EventLogError{Event: i + 1, Seq: change.Seq, Err: fmt.Errorf("decode the status of Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if event.Payload.Status == status {
			return &change, nil
		}
	}
	return nil, nil
}

type StatusChangeTo struct {
	StatusChange
	Status string
}

func NewestStatusChangeTo(events []json.RawMessage) (*StatusChangeTo, error) {
	change, err := NewestStatusChange(events, math.MaxInt64)
	if err != nil || change == nil {
		return nil, err
	}
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return nil, err
		}
		if event.Seq == change.Seq {
			return &StatusChangeTo{StatusChange: *change, Status: event.Status}, nil
		}
	}
	return nil, fmt.Errorf("Dispatch event %d changed the issue's status, and the issue events of its page hold no event of that sequence", change.Seq)
}

func (a DispatchArtifact) NeedsEventLog() bool {
	return a.MayQueueHandover() && a.Mark.Seq > 0
}

func (a DispatchArtifact) WithStatusChange(events []json.RawMessage) (DispatchArtifact, error) {
	changed, err := statusChangedAfter(events, a.Mark.Seq)
	if err != nil {
		return a, err
	}
	a.StatusChangedSeq = changed
	return a, nil
}

func statusChangedAfter(events []json.RawMessage, seq int64) (int64, error) {
	status, known := "", false
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return 0, err
		}
		if event.Seq > seq && known && event.Status != status {
			return event.Seq, nil
		}
		status, known = event.Status, true
	}
	return 0, nil
}
