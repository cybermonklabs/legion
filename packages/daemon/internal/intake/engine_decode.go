package intake

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/engineevent"
)

var ErrUnknownEngineEvent = errors.New("unknown engine event type")

// EngineEvent carries the routing fields shared by the engine event forms. Value points to
// the generated Go type for Type, not to an architect form or a legacy Dispatch payload.
type EngineEvent struct {
	Type      string
	EventID   string
	EventSeq  int64
	Project   string
	IssueKey  string
	Revision  int64
	RunEpoch  int64
	Mode      engineevent.EngineMode
	ModeEpoch int64
	Value     any
}

func DecodeEngineEvent(wire []byte) (EngineEvent, error) {
	var header struct {
		Type        string    `json:"type"`
		EventID     string    `json:"event_id"`
		EventSeq    int64     `json:"event_seq"`
		Project     string    `json:"project"`
		IssueKey    string    `json:"issue_key"`
		Revision    *int64    `json:"revision"`
		RunEpoch    *int64    `json:"run_epoch"`
		Mode        string    `json:"mode"`
		ModeEpoch   *int64    `json:"mode_epoch"`
		CommittedAt string    `json:"committed_at"`
		Payload     *struct{} `json:"payload"`
	}
	if err := json.Unmarshal(wire, &header); err != nil {
		return EngineEvent{}, fmt.Errorf("decode engine event envelope: %w", err)
	}
	invalid := func(field string) (EngineEvent, error) {
		return EngineEvent{}, fmt.Errorf("engine event %q (%s): missing or invalid %s", header.EventID, header.Type, field)
	}
	if header.Type == "" {
		return invalid("type")
	}
	value := engineevent.NewEngineEvent(header.Type + ".engine")
	if value == nil {
		return EngineEvent{}, fmt.Errorf("%w: %s", ErrUnknownEngineEvent, header.Type)
	}
	if header.RunEpoch == nil || *header.RunEpoch < 0 {
		return invalid("run_epoch")
	}
	if header.Mode != "a1" && header.Mode != "a2" {
		return invalid("mode")
	}
	if header.ModeEpoch == nil || *header.ModeEpoch < 0 {
		return invalid("mode_epoch")
	}
	if header.EventID == "" {
		return invalid("event_id")
	}
	if header.EventSeq < 1 {
		return invalid("event_seq")
	}
	if header.Project == "" {
		return invalid("project")
	}
	if header.CommittedAt == "" {
		return invalid("committed_at")
	}
	if header.Payload == nil {
		return invalid("payload")
	}
	var revision int64
	if header.Type != engineevent.EngineEventRankCommitted {
		if header.IssueKey == "" {
			return invalid("issue_key")
		}
		if header.Revision == nil || *header.Revision < 0 {
			return invalid("revision")
		}
		revision = *header.Revision
	}
	if err := json.Unmarshal(wire, value); err != nil {
		return EngineEvent{}, fmt.Errorf("decode %s event %q: %w", header.Type, header.EventID, err)
	}
	return EngineEvent{
		Type: header.Type, EventID: header.EventID, EventSeq: header.EventSeq,
		Project: header.Project, IssueKey: header.IssueKey, Revision: revision,
		RunEpoch: *header.RunEpoch, Mode: header.Mode, ModeEpoch: *header.ModeEpoch, Value: value,
	}, nil
}
