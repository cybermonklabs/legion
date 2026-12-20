// Package event is the harness log's event envelope, its kinds and their bodies, and the codec
// that holds every body to the text rule (text.go). It imports nothing of Envoy: the log, the
// driver, the executor and the gateway all read it, in any mode.
package event

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Event is one entry of a session's log. Seq and At are the log's: zero on an event a writer
// builds, set by the log when it commits. Epoch is the writer's lease epoch on a fenced write, 0 on
// a gateway input, and the Run epoch on an executor's result, kept for the record. Body is JSON
// that already keeps the text rule (New); Raw holds exact bytes the body cannot, such as a model
// reply's provider output or an output chunk.
type Event struct {
	Session uuid.UUID
	Seq     int64
	Kind    Kind
	At      time.Time
	Author  Author
	Epoch   int64
	Body    json.RawMessage
	Raw     []byte
}

// Kind names what an event records; the log's events.kind column holds it.
type Kind string

const (
	KindInput             Kind = "input"
	KindTurnStarted       Kind = "turn_started"
	KindModelReply        Kind = "model_reply"
	KindToolPlanned       Kind = "tool_planned"
	KindToolStarted       Kind = "tool_started"
	KindToolResult        Kind = "tool_result"
	KindCancelRequested   Kind = "cancel_requested"
	KindCompactRequested  Kind = "compact_requested"
	KindCloseRequested    Kind = "close_requested"
	KindWorkspaceSet      Kind = "workspace_set"
	KindCancelApplied     Kind = "cancel_applied"
	KindCompactionFailed  Kind = "compaction_failed"
	KindTurnEnded         Kind = "turn_ended"
	KindCheckpoint        Kind = "checkpoint"
	KindDocRevision       Kind = "doc_revision"
	KindSessionEnded      Kind = "session_ended"
	KindChildEndPublished Kind = "child_end_published"
	// KindOutputChunk is a slice of a tool's exact output. The log keeps it as an output_chunks row,
	// not as an entry of the sequence, so it has no seq.
	KindOutputChunk Kind = "output_chunk"
)

// Valid reports whether k is one of the kinds above.
func (k Kind) Valid() bool {
	switch k {
	case KindInput, KindTurnStarted, KindModelReply, KindToolPlanned, KindToolStarted, KindToolResult,
		KindCancelRequested, KindCompactRequested, KindCloseRequested, KindWorkspaceSet, KindCancelApplied,
		KindCompactionFailed, KindTurnEnded, KindCheckpoint, KindDocRevision, KindSessionEnded, KindChildEndPublished,
		KindOutputChunk:
		return true
	}
	return false
}

// Author is the part of the harness that wrote an event.
type Author string

const (
	AuthorGateway  Author = "gateway"
	AuthorDriver   Author = "driver"
	AuthorExecutor Author = "executor"
)

// Valid reports whether a is one of the authors above.
func (a Author) Valid() bool {
	return a == AuthorGateway || a == AuthorDriver || a == AuthorExecutor
}

// New is an event of kind by author whose Body is body encoded under the text rule (Encode).
func New(kind Kind, author Author, body any) (Event, error) {
	if !kind.Valid() {
		return Event{}, fmt.Errorf("event: unknown kind %q", kind)
	}
	if !author.Valid() {
		return Event{}, fmt.Errorf("event: unknown author %q", author)
	}
	encoded, err := Encode(body)
	if err != nil {
		return Event{}, fmt.Errorf("event: encode %s body: %w", kind, err)
	}
	return Event{Kind: kind, Author: author, Body: encoded}, nil
}

// Decode reads body as a T.
func Decode[T any](body json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		return v, fmt.Errorf("event: decode %T: %w", v, err)
	}
	return v, nil
}
