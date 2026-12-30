// Package forms turns the stored values of a session's list and record into the values of the rules, and back.
package forms

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Finished is the copy's finished entry. logID is the identity under which the copy's numbers count. nil gives nil.
func Finished(stored *stores.FinishedList, logID string) (*mailrules.ListEntry, error) {
	panic("signature only")
}

// Landed is an entry as the log holds it.
func Landed(value bus.StreamValue, logID string) (*mailrules.ListEntry, listentry.Entry, error) {
	panic("signature only")
}

// Unfinished is the entry that the copy says is being written.
func Unfinished(stored *stores.WritingList) (*mailrules.ListWrite, error) {
	panic("signature only")
}

// Kept is the entry that the log has taken, as the copy keeps it.
func Kept(entry mailrules.ListEntry, list listentry.List) (*stores.FinishedList, error) {
	panic("signature only")
}

func Row(row native.FanoutRow) (at mailrules.LogPosition, id string) {
	panic("signature only")
}

func Place(place native.FanoutPlace) mailrules.LogPosition {
	panic("signature only")
}

func Mark(stored *stores.WholeWanted, logID string) *mailrules.WholeWanted {
	panic("signature only")
}

func StoredMark(old *stores.WholeWanted, mark *mailrules.WholeWanted) *stores.WholeWanted {
	panic("signature only")
}

// Current is the list that the rules change. rights are those of its scope.
func Current(entry mailrules.ListEntry, stored listentry.List, rights mailrules.ListRights) mailrules.List {
	panic("signature only")
}

// Author is what a call adds to a list beside its topics.
type Author struct {
	Scope   json.RawMessage
	Owner   string
	SignIn  bool
	RestsOn *uint64
}

// Body is the stored text of next, written on before. It keeps the fields of before that this build does not know.
func Body(before *listentry.List, next mailrules.List, by Author) listentry.List {
	panic("signature only")
}

// Again is stored once more as what it was, for its age or after a loss: a list, an end or a handover.
func Again(stored listentry.List, entry mailrules.ListEntry, logID string) listentry.List {
	panic("signature only")
}

// Entry joins a write of the rules with its body for the log.
func Entry(write mailrules.ListWrite, list listentry.List) listentry.Entry {
	panic("signature only")
}

func Numbers(session string, record stores.Session) (mailrules.MailboxNumbers, error) {
	panic("signature only")
}

func PutNumbers(record *stores.Session, numbers mailrules.MailboxNumbers) error {
	panic("signature only")
}
