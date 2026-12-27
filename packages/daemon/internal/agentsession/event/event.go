// Package event is the harness log's event envelope, its kinds and their bodies, and the codec
// that holds every body to the text rule (text.go). It imports nothing of Envoy: the log, the
// driver, the executor and the gateway all read it, in any mode.
package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Event is one entry of a session's log. Seq and At are the log's: zero on an event a writer
// builds, set by the log when it commits. Epoch is the writer's lease epoch on a fenced write, 0 on
// a gateway input, and the Run epoch on an executor's result, kept for the record. Body is JSON
// that already keeps the text rule (New); Raw holds exact bytes the body cannot, such as a model
// reply's provider output or an output chunk. A writer sets Raw; a read of the log leaves it nil
// and sets RawSize to its length, since most readers never use the bytes, which the log's Raw
// reads.
type Event struct {
	Session uuid.UUID
	Seq     int64
	Kind    Kind
	Version int
	At      time.Time
	Author  Author
	Actor   Actor
	Epoch   int64
	Body    json.RawMessage
	Raw     []byte
	RawSize int
}

// ErrUnsupportedLayout means the reader does not support this event kind or version.
var ErrUnsupportedLayout = errors.New("event layout unsupported by this reader")

// CheckLayout refuses an event whose meaning this binary cannot interpret.
func (e Event) CheckLayout() error {
	if !e.Kind.Valid() {
		return fmt.Errorf("%w: seq %d has unknown log kind %q", ErrUnsupportedLayout, e.Seq, e.Kind)
	}
	if e.Kind == KindOutputChunk {
		return fmt.Errorf("event seq %d: an output chunk is not an ordered event", e.Seq)
	}
	if e.Version != 0 {
		return fmt.Errorf("%w: seq %d (%s) has unsupported version %d", ErrUnsupportedLayout, e.Seq, e.Kind, e.Version)
	}
	return nil
}

// Kind names what an event records; the log's events.kind column holds it.
type Kind string

const (
	KindInput            Kind = "input"
	KindTurnStarted      Kind = "turn_started"
	KindModelReply       Kind = "model_reply"
	KindModelCharge      Kind = "model_charge"
	KindToolPlanned      Kind = "tool_planned"
	KindLaunchReserved   Kind = "launch_reserved"
	KindToolStarted      Kind = "tool_started"
	KindToolResult       Kind = "tool_result"
	KindCancelRequested  Kind = "cancel_requested"
	KindCompactRequested Kind = "compact_requested"
	KindWorkspaceSet     Kind = "workspace_set"
	KindCancelApplied    Kind = "cancel_applied"
	KindCompactionFailed Kind = "compaction_failed"
	KindTurnEnded        Kind = "turn_ended"
	KindCheckpoint       Kind = "checkpoint"
	KindDocRevision      Kind = "doc_revision"
	KindStopRequested    Kind = "stop_requested"
	KindStopChildren     Kind = "stop_children"
	KindStopComplete     Kind = "stop_complete"
	KindChildStopped     Kind = "child_stopped"
	KindHoldSet          Kind = "hold_set"
	KindHoldReleased     Kind = "hold_released"
	KindProcessesEnded   Kind = "processes_ended"
	KindProcessesLost    Kind = "processes_lost"
	KindCgroupRetired    Kind = "cgroup_retired"
	KindEvidenceAsked    Kind = "evidence_asked"
	KindCallsFenced      Kind = "calls_fenced"
	KindEvidenceSettled  Kind = "evidence_settled"
	KindUseBegun         Kind = "use_begun"
	KindMigrated         Kind = "migrated"
	// KindOutputChunk is a slice of a tool's exact output. The log keeps it as an output_chunks row,
	// not as an entry of the sequence, so it has no seq.
	KindOutputChunk Kind = "output_chunk"
)

// Valid reports whether k is one of the kinds above.
func (k Kind) Valid() bool {
	switch k {
	case KindInput, KindTurnStarted, KindModelReply, KindModelCharge, KindToolPlanned, KindLaunchReserved, KindToolStarted, KindToolResult,
		KindCancelRequested, KindCompactRequested, KindWorkspaceSet, KindCancelApplied,
		KindCompactionFailed, KindTurnEnded, KindCheckpoint, KindDocRevision, KindOutputChunk,
		KindStopRequested, KindStopChildren, KindStopComplete, KindChildStopped, KindHoldSet,
		KindHoldReleased, KindProcessesEnded, KindProcessesLost, KindCgroupRetired, KindEvidenceAsked, KindCallsFenced,
		KindEvidenceSettled, KindUseBegun, KindMigrated:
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

type ActorKind string

const (
	ActorPerson  ActorKind = "person"
	ActorSession ActorKind = "session"
	ActorService ActorKind = "service"
)

// Actor is who an input acts for. Via names the service that relayed it, if any.
type Actor struct {
	Kind ActorKind
	ID   string
	Via  string
}

func Person(email string) Actor { return Actor{Kind: ActorPerson, ID: email} }

func SessionActor(id uuid.UUID) Actor { return Actor{Kind: ActorSession, ID: id.String()} }

func Service(name string) Actor { return Actor{Kind: ActorService, ID: name} }

func ParseActor(s string) (Actor, error) {
	kind, id, _ := strings.Cut(s, ":")
	a := Actor{Kind: ActorKind(kind), ID: id}
	if !a.Valid() {
		return Actor{}, fmt.Errorf("invalid actor %q", s)
	}
	return a, nil
}

func (a Actor) String() string { return string(a.Kind) + ":" + a.ID }

func (a Actor) Valid() bool {
	if a.ID == "" || !validActorText(a.ID) || !validActorText(a.Via) {
		return false
	}
	switch a.Kind {
	case ActorPerson:
		local, domain, _ := strings.Cut(a.ID, "@")
		return local != "" && domain != "" && !strings.Contains(domain, "@") &&
			strings.IndexFunc(a.ID, func(r rune) bool {
				return unicode.IsSpace(r) || unicode.ToLower(r) != r
			}) < 0
	case ActorSession:
		id, err := uuid.Parse(a.ID)
		return err == nil && id.String() == a.ID
	case ActorService:
		return a.Via == ""
	default:
		return false
	}
}

const unrecordedService = "unrecorded"

func (a Actor) IsUnrecorded() bool { return a.Kind == ActorService && a.ID == unrecordedService }

// CanAct excludes the migration marker from live requests while keeping old records readable.
func (a Actor) CanAct() bool {
	return a.Valid() && !a.IsUnrecorded() && a.Via != unrecordedService
}

func validActorText(s string) bool { return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 }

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
