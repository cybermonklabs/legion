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
