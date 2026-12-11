package streams

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// UpdateRows is Update over rows, a test's own, in place of the declared set.
func UpdateRows(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (Report, error) {
	return update(ctx, conn, rows, phase)
}

// CensusDeclared is Census over a test's own declared set.
func CensusDeclared(ctx context.Context, conn *nats.Conn, in CensusInput, declared []streamset.Stream) (Report, error) {
	return censusWithDeclared(ctx, conn, in, declared)
}

// UpdateRowsWithoutTheMarkerRefusal is UpdateRows with only its refusal of a row that sets
// subject_delete_marker_ttl (markerFailures) removed: the fault control of
// TestStreamsUpdateRefusesToSetASubjectDeleteMarkerTTL.
func UpdateRowsWithoutTheMarkerRefusal(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (Report, error) {
	if err := requirePhase(ctx, "streams update", phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	return makeAndRaise(ctx, conn, rows)
}

// UpdateRowsWithoutTheLoweringGuard is UpdateRows with only its refusal, before any store write,
// of every lowering and immutable flag (streamset.Lowerings) removed: such a difference then stops
// the run only at its store's turn, after the stores before it were made or raised. The fault
// control of the lowering refusals.
func UpdateRowsWithoutTheLoweringGuard(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (Report, error) {
	if err := requirePhase(ctx, "streams update", phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	if failures := markerFailures("streams update", rows); len(failures) > 0 {
		return Report{Failures: failures}, nil
	}
	return makeAndRaiseRefusing(ctx, conn, rows, func(streamset.Stream, streamset.Info) []streamset.Difference { return nil })
}

// LowerRowsWithoutTheByteCheck is LowerRows with only its check that a lowered byte limit holds the
// stored bytes and the barrier reserve removed: the fault control of
// TestStreamsLowerChecksBytesBeforeUpdating.
func LowerRowsWithoutTheByteCheck(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{skipByteCheck: true})
}

// LowerRowsWithoutTheCountCheck is LowerRows with only its check that a lowered message limit
// holds the stored messages and the barrier reserve removed: the fault control of
// TestStreamsLowerChecksMessageCountBeforeUpdating.
func LowerRowsWithoutTheCountCheck(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{skipCountCheck: true})
}

// LowerRowsWithoutTheAgeCheck is LowerRows with only its refusal of an age decrease removed: the
// fault control of TestStreamsLowerRefusesAnAgeDecrease.
func LowerRowsWithoutTheAgeCheck(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{skipAgeCheck: true})
}

// LowerRowsWithoutTheMarkerCheck is LowerRows with only its refusal of a store whose row or
// configuration sets subject_delete_marker_ttl removed: the fault control of
// TestStreamsLowerRefusesAMarkerEnabledTarget.
func LowerRowsWithoutTheMarkerCheck(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{skipMarkerCheck: true})
}

// LowerRowsWithAOneRecordReserve is LowerRows with a reserve of one barrier record on every bucket
// in place of BarrierReserve's: the fault control of the reserve, which admits a lowering one
// barrier put short of it.
func LowerRowsWithAOneRecordReserve(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{oneRecordReserve: true})
}

// RecordsStream is the records bucket's stream, which the census keeps with no configuration of
// the build's.
const RecordsStream = recordsStream

// Unswitchable is the census's stop for info's stream, kept as stream: the first setting nats-server
// cannot turn off once it is on that the table does not declare there, or empty.
func Unswitchable(info streamset.Info, stream streamset.Stream) string {
	return unswitchable(info, declaresMsgTTL(stream))
}
