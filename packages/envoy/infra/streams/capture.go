package streams

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
)

// CaptureBarrier has ENVOY_NOTIFICATIONS capture the subject of the hold's barrier on it
// (holdrecord.BarrierMessage), the one change it makes: it writes no other subject of the stream's
// row, no limit and no topology stamp. A stream that captures it already it leaves as it is, so a
// rerun changes nothing, and a missing one it leaves to `streams update`, whose row captures it.
// Before it adds the capture it runs denyRead, the read of the deployed auth service's deny of that
// subject to every client but the held operator, and refuses where that fails: a capture made before
// the deny would store what any client publishes there. It runs only while phase reads the hold row
// held (ErrWrongPhase).
func CaptureBarrier(ctx context.Context, conn *nats.Conn, phase Phase, denyRead func(context.Context) error) (Report, error) {
	if err := requirePhase(ctx, "streams update --barrier-capture", phase, natsgrant.OperatorPhaseHeld); err != nil {
		return Report{}, err
	}
	subject, _, _ := holdrecord.BarrierMessage(bus.Stream)
	read, found, err := reconcile.ReadStream(ctx, conn, bus.Stream)
	switch {
	case err != nil:
		return Report{Unknown: []string{"read " + bus.Stream + ": " + err.Error()}}, nil
	case !found:
		return Report{Left: []Finding{{Stream: bus.Stream, What: "missing: streams update makes it, capturing " + subject}}}, nil
	case slices.ContainsFunc(read.Config.Subjects, func(captured string) bool { return bus.SubjectContains(captured, subject) }):
		return Report{}, nil
	}
	if err := read.Set(ctx, conn, func(c *nats.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), subject) }); err != nil {
		return Report{}, err
	}
	if err := denyRead(ctx); err != nil {
		return Report{Failures: []Finding{{Stream: bus.Stream, What: "it does not capture " + subject + ", and streams update --barrier-capture adds the capture only behind the deny's read: " + err.Error(), Err: err}}}, nil
	}
	var report Report
	if err := read.Set(ctx, conn, func(c *nats.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), subject) }); err != nil {
		report.stop(bus.Stream, err, nil)
		return report, nil
	}
	report.Changes = []Finding{{Stream: bus.Stream, What: "captures " + subject}}
	return report, nil
}
