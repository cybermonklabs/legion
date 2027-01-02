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

// CountedIn gives at under name, one of the two names under which a number of log can stand: the present one, and the one
// just before it. A number counts under both up to the last one that is right in both, and a higher one counts as that
// one. Where at or name belongs to another log, at stays as it is.
func CountedIn(log stores.Identity, at mailrules.LogPosition, name string) mailrules.LogPosition {
	if at.LogSeq == 0 || at.LogID == name || at.LogID != log.Name && name != log.Name {
		return at
	}
	if before, through, known := log.Previous(); known && (at.LogID == before || name == before) {
		return mailrules.LogPosition{LogID: name, LogSeq: min(at.LogSeq, through)}
	}
	return at
}

// HandledThrough is the highest number that record's session has handled, or confirmed in its own mailbox, under the
// present name of log. Its LogSeq is 0 where neither counts in log.
func HandledThrough(record stores.Session, log stores.Identity) (mailrules.LogPosition, error) {
	handled, err := Handled(record)
	if err != nil {
		return mailrules.LogPosition{}, err
	}
	var last mailrules.LogPosition
	if handled != nil {
		last = CountedIn(log, mailrules.LogPosition{LogID: handled.LogID, LogSeq: handled.LogSeq}, log.Name)
	}
	place := position(record.Place, record.LogID)
	return mailrules.HigherPosition(last, CountedIn(log, mailrules.LogPosition{LogID: place.LogID, LogSeq: place.LogSeq}, log.Name), log.Name), nil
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
