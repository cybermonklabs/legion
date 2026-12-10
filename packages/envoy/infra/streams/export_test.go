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
