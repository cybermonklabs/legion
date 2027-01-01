package forms

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type handledCopy struct {
	LogID     string `json:"log_id"`
	LogSeq    uint64 `json:"log_seq"`
	MessageID string `json:"message_id"`
}

func (h handledCopy) check() error {
	if h.LogID == "" || h.LogSeq == 0 || h.LogSeq > native.JSONSequenceMax || h.MessageID == "" {
		return errors.New("the copy that the host has handled is malformed")
	}
	return nil
}

// Handled is the highest copy that the host of record's session has handled, or nil if record names none. One without a
// log_id counts under the record's log.
func Handled(record stores.Session) (*mailrules.Handled, error) {
	if record.Handled == nil {
		return nil, nil
	}
	stored := handledCopy{LogID: record.LogID}
	if _, err := jsonobject.DecodeInto(record.Handled, &stored); err != nil {
		return nil, unread("handled", err)
	}
	if err := stored.check(); err != nil {
		return nil, unread("handled", err)
	}
	handled := mailrules.Handled(stored)
	return &handled, nil
}

// HandledThrough is the highest number of the log logID that record's session has handled, or confirmed in its own
// mailbox. Its LogSeq is 0 where neither counts under logID.
func HandledThrough(record stores.Session, logID string) (mailrules.LogPosition, error) {
	through := mailrules.LogPosition{LogID: logID}
	handled, err := Handled(record)
	if err != nil {
		return through, err
	}
	if handled != nil && handled.LogID == logID {
		through.LogSeq = handled.LogSeq
	}
	if place := position(record.Place, record.LogID); place.LogID == logID {
		through.LogSeq = max(through.LogSeq, place.LogSeq)
	}
	return through, nil
}

// PutHandled writes handled into record with the fields that this build does not know, and takes it out where handled is
// nil. It leaves record as it was on an error. It always names the log, so that a later LogID of record does not move the
// number to another log.
func PutHandled(record *stores.Session, handled *mailrules.Handled) error {
	if handled == nil {
		record.Handled = nil
		return nil
	}
	stored := handledCopy(*handled)
	if err := stored.check(); err != nil {
		return unwritten("handled", err)
	}
	body, err := putObject(record.Handled, stored)
	if err != nil {
		return unwritten("handled", err)
	}
	record.Handled = body
	return nil
}
