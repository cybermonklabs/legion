package intake

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type StatusChange struct {
	Seq         int64
	Changed     bool
	Actor       dispatch.Actor
	DaemonActor bool
	Requester   claim.Role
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
		Changed    []string `json:"changed"`
		StatusRole string   `json:"status_role"`
	}
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.Changed = statusChanged(event.Type, issue.Changed)
	change.Requester = statusRequester(event, change.Changed, issue.StatusRole)
	return change, nil
}

// statusRequester names the controller as the author of a status change that Dispatch marked
// status_role controller, when the controller's own session wrote it.
func statusRequester(event dispatchEvent, changed bool, role string) claim.Role {
	if changed && role == string(claim.RoleController) && event.Actor.Kind == "session" &&
		event.Actor.ID != "" && !event.daemonActor() {
		return claim.RoleController
	}
	return ""
}

func statusChanged(typ string, changed []string) bool {
	return typ == "issue.closed" || typ == "issue.updated" && slices.Contains(changed, "status")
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
