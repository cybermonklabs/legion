// Package cirecord publishes the listener's CI record (internal/cistore) for code outside Envoy's
// tree that reads or writes it, such as Dispatch's CI results and its tests: a head's record and
// its parts, their keys, and the readers of the CI state bucket. It holds only aliases
// of internal/cistore's types, its constants and forwarders of its functions, so internal/cistore
// stays the one place the record is described and changed, and an alias keeps a value's type, so a
// record built here is the one the listener stores.
package cirecord

import (
	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
)

// A head's record and its parts.
type (
	State           = cistore.State
	Check           = cistore.Check
	CheckRunRef     = cistore.CheckRunRef
	Suite           = cistore.Suite
	SuiteFacts      = cistore.SuiteFacts
	Status          = cistore.Status
	StatusRef       = cistore.StatusRef
	StatusGroup     = cistore.StatusGroup
	Attempt         = cistore.Attempt
	Summary         = cistore.Summary
	SettlementClaim = cistore.SettlementClaim
	ConcludedRun    = cistore.ConcludedRun
	CIOKRun         = cistore.CIOKRun
	AppRun          = cistore.AppRun
	OverflowError   = cistore.OverflowError
	SummaryObserver = cistore.SummaryObserver
	Reader          = cistore.Reader
)

// RecordWait bounds one Record or RecordSuite of the listener's store as a whole.
const RecordWait = cistore.RecordWait

// Key is the key of a head's record in the CI state bucket.
func Key(owner string, repo string, number string, sha string) string {
	return cistore.Key(owner, repo, number, sha)
}

// RevisionKey folds the spellings of a head whose records one read merges.
func RevisionKey(owner string, repo string, number string, sha string) string {
	return cistore.RevisionKey(owner, repo, number, sha)
}

func SummaryOf(s State) Summary {
	return cistore.SummaryOf(s)
}

func OpenReader(conn *nats.Conn, js nats.JetStreamContext, opts ...cistore.ReaderOption) (*Reader, error) {
	return cistore.OpenReader(conn, js, opts...)
}

func NewClientReader(client *bus.Client, opts ...cistore.ReaderOption) *cistore.ClientReader {
	return cistore.NewClientReader(client, opts...)
}

func WithReaderClock(c clock.Clock) cistore.ReaderOption {
	return cistore.WithReaderClock(c)
}

func WithSettlerLookup() cistore.ReaderOption {
	return cistore.WithSettlerLookup()
}
