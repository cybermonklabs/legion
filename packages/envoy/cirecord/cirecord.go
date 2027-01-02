// Package cirecord publishes the listener's CI record (internal/cistore) for code outside Envoy's
// tree that reads or writes it, such as Dispatch's CI results and its tests: a head's record and
// its parts, their keys, and the readers and writers of the CI state bucket. It holds only aliases
// of internal/cistore's types, its constants and forwarders of its functions, so internal/cistore
// stays the one place the record is described and changed, and an alias keeps a value's type, so a
// record built here is the one the listener stores.
package cirecord

import (
	"context"

	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

// A head's record and its parts.
type (
	State           = cistore.State
	Check           = cistore.Check
	CheckRunRef     = cistore.CheckRunRef
	CheckRunDetail  = cistore.CheckRunDetail
	RunCounts       = cistore.RunCounts
	Suite           = cistore.Suite
	SuiteFacts      = cistore.SuiteFacts
	Status          = cistore.Status
	StatusRef       = cistore.StatusRef
	StatusGroup     = cistore.StatusGroup
	Attempt         = cistore.Attempt
	Carriage        = cistore.Carriage
	HeadRecord      = cistore.HeadRecord
	HeadListing     = cistore.HeadListing
	Summary         = cistore.Summary
	SettlementClaim = cistore.SettlementClaim
	ConcludedRun    = cistore.ConcludedRun
	CIOKRun         = cistore.CIOKRun
	AppRun          = cistore.AppRun
	Marks           = cistore.Marks
	MarksCursor     = cistore.MarksCursor
	OverflowError   = cistore.OverflowError
	VerifyStop      = cistore.VerifyStop
	VerifyPlace     = cistore.VerifyPlace
	Reader          = cistore.Reader
	ClientReader    = cistore.ClientReader
	ReaderOption    = cistore.ReaderOption
	ReadCount       = cistore.ReadCount
	RecordRevisions = cistore.RecordRevisions
	VerifyWatch     = cistore.VerifyWatch
	Writer          = cistore.Writer
	WriterOption    = cistore.WriterOption
)

// Retirement is how Writer.RetireVerify retired a head's verify request.
type Decision = cistore.Decision

type HeldRecord = cistore.HeldRecord

type Retirement = cistore.Retirement

const (
	RetirementRefused  = cistore.RetirementRefused
	RetirementStopped  = cistore.RetirementStopped
	RetirementAnswered = cistore.RetirementAnswered
	RetirementEnded    = cistore.RetirementEnded
)

const DecisionNew = cistore.DecisionNew

var ErrRecordOverflowed = cistore.ErrRecordOverflowed

// RecordWait bounds the write of one Record or RecordSuite of the listener's store.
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

func OpenReader(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, opts ...ReaderOption) (*Reader, error) {
	return cistore.OpenReader(ctx, conn, js, opts...)
}

func WithReaderClock(c clock.Clock) ReaderOption {
	return cistore.WithReaderClock(c)
}

func WithSettlerLookup() ReaderOption {
	return cistore.WithSettlerLookup()
}

func OpenWriter(conn *nats.Conn, js nats.JetStreamContext, logger *logging.Logger, requests *VerifyWatch, opts ...WriterOption) (*Writer, error) {
	return cistore.OpenWriter(conn, js, logger, requests, opts...)
}

func WithWriterClock(c clock.Clock) WriterOption {
	return cistore.WithWriterClock(c)
}

func NewVerifyWatch(logger *logging.Logger, options ...kvwatch.Option) *VerifyWatch {
	return cistore.NewVerifyWatch(logger, options...)
}

func NewClientReader(client *bus.Client, opts ...ReaderOption) *ClientReader {
	return cistore.NewClientReader(client, opts...)
}

func NewRecordRevisions(client *bus.Client, c clock.Clock) *RecordRevisions {
	return cistore.NewRecordRevisions(client, c)
}

func WithReadCount(ctx context.Context) (context.Context, *ReadCount) {
	return cistore.WithReadCount(ctx)
}

func WithWriterMergeApps(window, bot string) WriterOption {
	return cistore.WithWriterMergeApps(window, bot)
}

func DecodeState(entry kvwatch.Entry) (State, bool, error) {
	return cistore.DecodeState(entry)
}

func MergeStates(states ...State) State {
	return cistore.MergeStates(states...)
}

func SettlementReady(st State) bool {
	return cistore.SettlementReady(st)
}

func IsStreamChanged(err error) bool {
	return cistore.IsStreamChanged(err)
}
