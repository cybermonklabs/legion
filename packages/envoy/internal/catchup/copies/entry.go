// Package copies reads one stored entry of a mailbox and says what of it a session may get.
package copies

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	session, _, ok := native.ParseSessionMailbox(value.Subject)
	if !ok {
		return Entry{}, fmt.Errorf("%w: it stands on %q", ErrNoEntry, value.Subject)
	}
	lines, err := nats.DecodeHeadersMsg(value.Header)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %w", ErrNoEntry, err)
	}
	header, known, err := native.ParseStoredCopy(lines)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %w", ErrNoEntry, err)
	}
	e := Entry{Seq: value.Seq, Session: session, Subject: value.Subject, Header: header, StoredAt: value.StoredAt.UnixMilli()}
	switch {
	case !known:
		e.Fault = fmt.Errorf("copies: an entry of the kind %q, which is of a later release", header.Kind)
	case header.Kind == native.CopyKindGap:
		gap, err := readGap(value.Data)
		if err != nil {
			gap = native.FanoutGap{Since: uint64(e.StoredAt)}
		}
		e.Gap, e.Fault = &gap, err
	case header.Kind == native.CopyKindProjectRemoved:
		e.Removed, e.Fault = orFault(native.DecodeRemovalBody(value.Data))
	default:
		e.Body, e.Fault = orFault(native.DecodeCopyBody(header.Kind, value.Data))
	}
	return e, nil
}

func orFault[T any](body T, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	return &body, nil
}

var reasonWord = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// readGap also takes a reason or a field of a later release. native refuses both, so it reads the other fields beside
// a reason that it knows.
func readGap(data []byte) (native.FanoutGap, error) {
	gap, fault := native.DecodeFanoutGap(data)
	if fault == nil {
		return gap, nil
	}
	var later struct {
		Reason         string          `json:"reason"`
		LastLostLogSeq json.RawMessage `json:"last_lost_log_seq,omitempty"`
		Since          json.RawMessage `json:"since,omitempty"`
	}
	if json.Unmarshal(data, &later) != nil || !reasonWord.MatchString(later.Reason) {
		return native.FanoutGap{}, fault
	}
	reason := later.Reason
	later.Reason = native.FanoutGapStoodStill
	known, err := json.Marshal(later)
	if err != nil {
		return native.FanoutGap{}, fault
	}
	if gap, err = native.DecodeFanoutGap(known); err != nil {
		return native.FanoutGap{}, fault
	}
	gap.Reason = reason
	return gap, nil
}
