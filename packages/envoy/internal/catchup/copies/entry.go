// Package copies reads one stored entry of a mailbox and says what of it a session may get.
package copies

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrNoEntry says that the value has no header or subject of a session's mailbox.
var ErrNoEntry = errors.New("copies: no entry of a session's mailbox")

// Entry is one stored entry of a session's mailbox. One without a Fault has the one of Body, Removed and Gap that its
// kind has.
type Entry struct {
	Seq     uint64
	Session string
	Subject string
	Header  native.CopyHeader
	// StoredAt is in milliseconds since 1970.
	StoredAt int64
	Body     *native.CopyBody
	Removed  *native.RemovalBody
	// Gap stands for every entry of the kind gap, since its header alone says that mail may be missing. Where its body
	// cannot be read, Gap has no reason and the time at which the entry was stored, and Fault is set too.
	Gap *native.FanoutGap
	// Fault says why the body cannot be read, or that the kind is of a later release. The header is right all the same.
	Fault error
}

// Read reads a stored value as an entry of a session's mailbox. Its error is always ErrNoEntry.
func Read(value bus.StreamValue) (Entry, error) {
	lines, err := nats.DecodeHeadersMsg(value.Header)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %w", ErrNoEntry, err)
	}
	return Of(value, lines)
}

// Of is Read for a value whose header is in lines, as a consumer delivers it.
func Of(value bus.StreamValue, lines nats.Header) (Entry, error) {
	session, _, ok := native.ParseSessionMailbox(value.Subject)
	if !ok {
		return Entry{}, fmt.Errorf("%w: it stands on %q", ErrNoEntry, value.Subject)
	}
	header, known, err := native.ParseStoredCopy(lines)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %w", ErrNoEntry, err)
	}
	e := Entry{Seq: value.Seq, Session: session, Subject: value.Subject, Header: header, StoredAt: value.StoredAt.UnixMilli()}
	switch {
	case !known:
		e.Fault = fmt.Errorf("copies: an entry of the kind %q, which is of a later release", header.Kind)
	case header.Kind == native.SessionLiveGap:
		gap, err := readGap(value.Data)
		if err != nil {
			gap = native.FanoutGap{Since: uint64(e.StoredAt)}
		}
		e.Gap, e.Fault = &gap, err
	case header.Kind == native.SessionMailCopyKindProjectRemoved:
		e.Removed, e.Fault = orFault(native.DecodeRemovalBody(value.Data))
	default:
		e.Body, e.Fault = orFault(native.DecodeCopyBody(header.Kind, value.Data))
	}
	return e, nil
}

// FirstSubject returns the subject under which the entry's message was first stored. subject is the one that it has in
// the log. Where the message was handed over and nobody can tell its first subject, known is false and first is subject.
func (e Entry) FirstSubject(subject string) (first string, known bool) {
	switch e.Header.FirstSubject {
	case "":
		return subject, true
	case native.FirstSubjectUnknown:
		return subject, false
	}
	return e.Header.FirstSubject, true
}

// IsInput reports whether the entry's message is an instruction of the daemon to one session.
func (e Entry) IsInput() bool {
	if e.Body == nil {
		return false
	}
	first, _ := e.FirstSubject(e.Body.OriginSubject)
	return visible.InputSession(e.Body.OriginSubject) != "" || visible.InputSession(first) != ""
}

// Mentions reports whether the message of an entry with a Body mentions session. A message whose mention keys take more
// than native.CopyMentionKeysMaxBytes is stored without them, and then its own text shows them. Such a long text that
// cannot be decoded counts as a mention. Envoy's word in place of a text that was too large shows no mention.
func (e Entry) Mentions(session string) bool {
	if len(e.Body.MentionDedupeKeys) != 0 || len(e.Body.Body) <= native.CopyMentionKeysMaxBytes {
		return e.Body.MentionDedupeKeys[session] != ""
	}
	text, err := listenerwire.DecodeEnvelope([]byte(e.Body.Body))
	return err != nil || text.MentionDedupeKeys[session] != ""
}

func orFault[T any](body T, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	return &body, nil
}

func readGap(data []byte) (native.FanoutGap, error) {
	gap, fault := native.DecodeFanoutGap(data)
	if fault == nil {
		return gap, nil
	}
	var later struct {
		Reason         json.RawMessage `json:"reason,omitempty"`
		LastLostLogSeq json.RawMessage `json:"last_lost_log_seq,omitempty"`
		LogSeq         json.RawMessage `json:"log_seq,omitempty"`
		LogTime        json.RawMessage `json:"log_time,omitempty"`
		Since          json.RawMessage `json:"since,omitempty"`
	}
	if json.Unmarshal(data, &later) != nil {
		return native.FanoutGap{}, fault
	}
	if string(later.Reason) != `"`+native.FanoutGapCopyMissing+`"` {
		later.LogSeq, later.LogTime = nil, nil
	}
	known, err := json.Marshal(later)
	if err != nil {
		return native.FanoutGap{}, fault
	}
	if gap, err = native.DecodeFanoutGap(known); err != nil {
		return native.FanoutGap{}, fault
	}
	return gap, nil
}
